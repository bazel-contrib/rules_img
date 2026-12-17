package deploy

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	registryv1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/bazel-contrib/rules_img/img_tool/pkg/api"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/referrers"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/registryopts"
)

const (
	testSPDX          = "application/spdx+json"
	testBundle        = "application/vnd.dev.sigstore.bundle.v0.3+json"
	testSignPredicate = "https://sigstore.dev/cosign/sign/v1"
)

// handlerRoundTripper serves requests from an in-process handler.
type handlerRoundTripper struct{ handler http.Handler }

func (h handlerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	// A client-built request may carry a nil Body, which a handler reached
	// through a real server never sees.
	served := req.Clone(req.Context())
	if served.Body == nil {
		served.Body = http.NoBody
	}
	// RoundTrippers must close the request body, including file-backed blob uploads.
	defer served.Body.Close()
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, served)
	resp := rec.Result()
	resp.Request = req
	return resp, nil
}

// mapVFS serves the taggables of a referrer plan.
type mapVFS map[registryv1.Hash]remote.Taggable

func (m mapVFS) Taggable(digest registryv1.Hash) (remote.Taggable, error) { return m[digest], nil }
func (m mapVFS) Digests() ([]registryv1.Hash, error)                      { return nil, nil }
func (m mapVFS) SizeOf(registryv1.Hash) (int64, error)                    { return 0, nil }

func testArtifact(t *testing.T, subject registryv1.Descriptor, configMediaType, predicateType, marker string) registryv1.Image {
	t.Helper()
	image, err := mutate.AppendLayers(mutate.MediaType(empty.Image, types.OCIManifestSchema1), static.NewLayer([]byte(marker), "application/vnd.test.blob"))
	if err != nil {
		t.Fatal(err)
	}
	image = mutate.ConfigMediaType(image, types.MediaType(configMediaType))
	annotations := map[string]string{"marker": marker}
	if predicateType != "" {
		annotations[referrers.AnnotationBundlePredicateType] = predicateType
	}
	image = mutate.Annotations(image, annotations).(registryv1.Image)
	return mutate.Subject(image, subject).(registryv1.Image)
}

func descriptorOf(t *testing.T, image registryv1.Image) registryv1.Descriptor {
	t.Helper()
	digest, err := image.Digest()
	if err != nil {
		t.Fatal(err)
	}
	size, _ := image.Size()
	mediaType, _ := image.MediaType()
	return registryv1.Descriptor{MediaType: mediaType, Digest: digest, Size: size}
}

func apiDescriptor(d registryv1.Descriptor) api.Descriptor {
	return api.Descriptor{MediaType: string(d.MediaType), Digest: d.Digest.String(), Size: d.Size}
}

// referrerFixture is a registry holding two images pushed before, with
// referrers, and a deploy that pushes both again: one with a new SBOM and a new
// signature, the other with no referrers at all.
type referrerFixture struct {
	handler http.Handler
	writer  *referrers.Writer
	repo    name.Repository

	image, bare                     registryv1.Descriptor
	oldSBOM, oldSignature, oldOther registryv1.Descriptor
	sameSBOM, bareReferrer          registryv1.Descriptor
	newSBOM, newSignature           registryv1.Descriptor
	ops                             []api.IndexedPushDeployOperation
	vfs                             mapVFS
	signed                          []signedArtifacts
}

func newReferrerFixture(t *testing.T) *referrerFixture {
	t.Helper()
	f := &referrerFixture{handler: registry.New(registry.Logger(log.New(io.Discard, "", 0)))}
	rt := handlerRoundTripper{handler: f.handler}
	pusher, err := remote.NewPusher(remote.WithTransport(rt))
	if err != nil {
		t.Fatal(err)
	}
	f.writer = referrers.NewWriter(pusher, referrers.Options{Transport: rt, Remote: []remote.Option{remote.WithTransport(rt)}})
	f.repo, err = name.NewRepository("reg.example.com/team/app")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	push := func(image registryv1.Image) registryv1.Descriptor {
		d := descriptorOf(t, image)
		if err := f.writer.Push(ctx, f.repo.Digest(d.Digest.String()), image); err != nil {
			t.Fatal(err)
		}
		return d
	}

	image, _ := random.Image(64, 1)
	bare, _ := random.Image(64, 1)
	f.image, f.bare = push(image), push(bare)
	f.oldSBOM = push(testArtifact(t, f.image, testSPDX, "", "old sbom"))
	f.oldSignature = push(testArtifact(t, f.image, testBundle, testSignPredicate, "old signature"))
	f.oldOther = push(testArtifact(t, f.image, "application/vnd.test.other", "", "other"))
	// Reproducible: the deploy pushes it again.
	sameSBOM := testArtifact(t, f.image, testSPDX, "", "same sbom")
	f.sameSBOM = push(sameSBOM)
	f.bareReferrer = push(testArtifact(t, f.bare, testSPDX, "", "bare sbom"))

	newSBOM := testArtifact(t, f.image, testSPDX, "", "new sbom")
	f.newSBOM = descriptorOf(t, newSBOM)
	newSignature := testArtifact(t, f.image, testBundle, testSignPredicate, "new signature")
	f.newSignature = descriptorOf(t, newSignature)

	op := func(d registryv1.Descriptor, referrer bool) api.IndexedPushDeployOperation {
		var o api.IndexedPushDeployOperation
		o.Registry, o.Repository = "reg.example.com", "team/app"
		o.Root = apiDescriptor(d)
		o.RootKind = "manifest"
		o.Referrer = referrer
		return o
	}
	f.ops = []api.IndexedPushDeployOperation{
		op(f.image, false), op(f.bare, false), op(f.newSBOM, true), op(f.sameSBOM, true),
	}
	f.vfs = mapVFS{f.newSBOM.Digest: newSBOM, f.sameSBOM.Digest: sameSBOM}
	f.signed = []signedArtifacts{{registry: "reg.example.com", repository: "team/app", subject: apiDescriptor(f.image), imgs: []registryv1.Image{newSignature}}}
	return f
}

func (f *referrerFixture) listed(t *testing.T, subject registryv1.Descriptor) []string {
	t.Helper()
	rt := handlerRoundTripper{handler: f.handler}
	descriptors, _, err := referrers.List(context.Background(), f.repo, subject.Digest.String(), nil, referrers.Options{Transport: rt, Remote: []remote.Option{remote.WithTransport(rt)}})
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, d := range descriptors {
		out = append(out, d.Digest.String())
	}
	slices.Sort(out)
	return out
}

func digestList(ds ...registryv1.Descriptor) []string {
	out := []string{}
	for _, d := range ds {
		out = append(out, d.Digest.String())
	}
	slices.Sort(out)
	return out
}

func TestReferrerPlanRemovesExisting(t *testing.T) {
	for _, tc := range []struct {
		name      string
		policy    referrerPolicy
		wantImage func(f *referrerFixture) []string
	}{
		{
			name:   "append",
			policy: referrerPolicy{},
			wantImage: func(f *referrerFixture) []string {
				return digestList(f.oldSBOM, f.oldSignature, f.oldOther, f.sameSBOM)
			},
		},
		{
			// The deploy pushes an SBOM and a signature: older ones of those
			// kinds go, but the one pushed again stays.
			name:   "replace same type",
			policy: referrerPolicy{replaceSameType: true},
			wantImage: func(f *referrerFixture) []string {
				return digestList(f.oldOther, f.sameSBOM)
			},
		},
		{
			name:   "clear",
			policy: referrerPolicy{clear: true},
			wantImage: func(f *referrerFixture) []string {
				return digestList(f.sameSBOM)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReferrerFixture(t)
			plan := newReferrerPlan()
			if err := plan.addPushOperations(f.ops, f.vfs, "", ""); err != nil {
				t.Fatal(err)
			}
			if err := plan.addSignatures(f.signed); err != nil {
				t.Fatal(err)
			}
			if err := plan.removeExisting(context.Background(), f.writer, tc.policy, 4, io.Discard); err != nil {
				t.Fatalf("removeExisting() = %v", err)
			}
			if got, want := f.listed(t, f.image), tc.wantImage(f); !slices.Equal(got, want) {
				t.Errorf("the image has the referrers %v, want %v", got, want)
			}
			// The deploy attaches nothing to the other image: its referrers
			// stay, whatever the policy.
			if got, want := f.listed(t, f.bare), digestList(f.bareReferrer); !slices.Equal(got, want) {
				t.Errorf("the image without new referrers has the referrers %v, want %v", got, want)
			}
		})
	}
}

// The children of a referrer index can be referrers of their own subjects: their
// kinds are recorded for those subjects, so that a replacing policy removes the
// older referrers of the same kinds there too.
func TestReferrerPlanRecordsChildReferrers(t *testing.T) {
	f := newReferrerFixture(t)
	child := testArtifact(t, f.bare, "application/spdx+json", "", "child of the index")
	childDescriptor := descriptorOf(t, child)
	f.ops[2].Manifests = []api.ManifestDeployInfo{{Descriptor: apiDescriptor(childDescriptor)}}
	f.vfs[childDescriptor.Digest] = child

	plan := newReferrerPlan()
	if err := plan.addPushOperations(f.ops, f.vfs, "", ""); err != nil {
		t.Fatal(err)
	}
	target := referrerTarget{repository: f.repo.Name(), subject: f.bare.Digest.String()}
	if want := referrers.ManifestKind("", "application/spdx+json", nil); !plan.kinds[target][want] {
		t.Errorf("the kinds planned for the child's subject are %v, want them to include %q", plan.kinds[target], want)
	}
}

// The registry and repository overrides decide where existing referrers are
// looked for, as they decide where the deploy pushes.
func TestReferrerPlanFollowsOverrides(t *testing.T) {
	f := newReferrerFixture(t)
	for i := range f.ops {
		f.ops[i].Registry, f.ops[i].Repository = "elsewhere.example.com", "other/name"
	}
	plan := newReferrerPlan()
	if err := plan.addPushOperations(f.ops, f.vfs, "reg.example.com", "team/app"); err != nil {
		t.Fatal(err)
	}
	if err := plan.removeExisting(context.Background(), f.writer, referrerPolicy{clear: true}, 1, io.Discard); err != nil {
		t.Fatalf("removeExisting() = %v", err)
	}
	if got, want := f.listed(t, f.image), digestList(f.sameSBOM); !slices.Equal(got, want) {
		t.Errorf("the image has the referrers %v, want %v", got, want)
	}
}

func TestParseReferrerPolicy(t *testing.T) {
	for _, tc := range []struct {
		clear    bool
		sameType string
		want     referrerPolicy
		wantErr  bool
	}{
		{sameType: "", want: referrerPolicy{}},
		{sameType: "append", want: referrerPolicy{}},
		{sameType: "replace", want: referrerPolicy{replaceSameType: true}},
		{clear: true, sameType: "append", want: referrerPolicy{clear: true}},
		{sameType: "overwrite", wantErr: true},
	} {
		got, err := parseReferrerPolicy(tc.clear, tc.sameType)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("parseReferrerPolicy(%v, %q) = %+v, %v; want %+v, error %v", tc.clear, tc.sameType, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestWorkerRejectsReferrerFlags(t *testing.T) {
	for _, arg := range []string{"--clear-referrers", "--same-type-referrers=replace"} {
		if _, err := parseWorkerArgs([]string{"--request-file=r.json", arg}); err == nil {
			t.Errorf("parseWorkerArgs(%q) succeeded, want an error", arg)
		}
		if err := rejectWorkerReferrerFlags([]string{"--jobs=4", arg}); err == nil {
			t.Errorf("rejectWorkerReferrerFlags(%q) succeeded, want an error", arg)
		}
	}
}

// Act as the Docker CLI on all platforms. Save one input stream per invocation.
func TestMain(m *testing.M) {
	if dir := os.Getenv("RULES_IMG_TEST_LOAD_DIR"); dir != "" {
		if !slices.Equal(os.Args[1:], []string{"image", "load"}) {
			os.Exit(2)
		}
		f, err := os.CreateTemp(dir, "load-*")
		if err != nil {
			os.Exit(3)
		}
		_, err = io.Copy(f, os.Stdin)
		if f.Close() != nil || err != nil {
			os.Exit(4)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// Neither preparation nor execution of a local load should interrupt replacement
// between removal and publication of the new referrer.
func TestLoadBeforeReferrerRemoval(t *testing.T) {
	const conflict = "conflicting containerd name"
	const missingLoader = "no-such-test-loader"
	clear := referrerPolicy{clear: true}
	replace := referrerPolicy{replaceSameType: true}
	for _, tc := range []struct {
		name    string
		policy  referrerPolicy
		wantErr string
	}{
		{"clear/conflict", clear, conflict},
		{"replace/conflict", replace, conflict},
		{"clear/loader failure", clear, missingLoader},
		{"replace/loader failure", replace, missingLoader},
		{"clear/success", clear, ""},
		{"replace/success", replace, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Force the Docker stream path without discovering or using a real daemon.
			t.Setenv("DOCKER_HOST", "tcp://docker.invalid:2376")
			t.Setenv("DOCKER_CONFIG", t.TempDir())
			loads := t.TempDir()
			t.Setenv("LOADER_BINARY", filepath.Join(loads, missingLoader))
			if tc.wantErr == "" {
				self, err := os.Executable()
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("LOADER_BINARY", self)
				t.Setenv("RULES_IMG_TEST_LOAD_DIR", loads)
			}
			for _, key := range []string{"IMG_REGISTRY_GATEWAY", "IMG_REGISTRY_PUSH_GATEWAY", "IMG_REGISTRY_PULL_GATEWAY"} {
				t.Setenv(key, "")
			}
			f := newReferrerFixture(t)
			before := f.listed(t, f.image)
			var writes atomic.Int32
			original := remote.DefaultTransport
			if registryopts.Insecure() {
				// Use the test transport even if the process cached another one.
				registryopts.SetInsecure(false)
				t.Cleanup(func() { registryopts.SetInsecure(true) })
			}
			remote.DefaultTransport = handlerRoundTripper{handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet && r.Method != http.MethodHead {
					writes.Add(1)
				}
				f.handler.ServeHTTP(w, r)
			})}
			t.Cleanup(func() { remote.DefaultTransport = original })

			// Deploy the fixture's already-generated replacement as a referrer.
			// Only the preflight cases collide after Docker qualification.
			dirs, dm, _ := buildSharedLayerLayouts(t, "reg.example.com", 2, 0)
			dm.Settings.LoadStrategy = "eager"
			tags := []string{"team/demo:dev", "team/demo:other"}
			if tc.wantErr == conflict {
				tags[1] = "docker.io/team/demo:dev"
			}
			for i, tag := range tags {
				var op api.PushDeployOperation
				if err := json.Unmarshal(dm.Operations[i], &op); err != nil {
					t.Fatal(err)
				}
				op.Command = "load"
				b, err := json.Marshal(api.LoadDeployOperation{BaseCommandOperation: op.BaseCommandOperation, Daemon: "docker", Tags: []string{tag}})
				if err != nil {
					t.Fatal(err)
				}
				dm.Operations[i] = b
			}
			dir := t.TempDir()
			lp, err := layout.Write(dir, empty.Index)
			if err != nil {
				t.Fatal(err)
			}
			sig := f.signed[0].imgs[0]
			if err := lp.AppendImage(sig); err != nil {
				t.Fatal(err)
			}
			manifest, err := sig.Manifest()
			if err != nil {
				t.Fatal(err)
			}
			root := apiDescriptor(f.newSignature)
			push, err := json.Marshal(api.PushDeployOperation{
				BaseCommandOperation: api.BaseCommandOperation{Command: "push", RootKind: "manifest", Root: root, Manifests: []api.ManifestDeployInfo{{
					Descriptor: root, Config: apiDescriptor(manifest.Config), LayerBlobs: []api.LayerBlob{{Descriptor: apiDescriptor(manifest.Layers[0])}},
				}}},
				PushTarget: api.PushTarget{Registry: f.repo.RegistryStr(), Repository: f.repo.RepositoryStr()}, Referrer: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			dm.Operations = append(dm.Operations, push)
			raw, err := json.Marshal(dm)
			if err != nil {
				t.Fatal(err)
			}
			err = DeployWithExtras(context.Background(), raw, DeployOptions{Jobs: 1, OCILayouts: append(dirs, dir), Referrers: tc.policy})
			if tc.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				checkLoadedTags(t, loads, tags)
				want := digestList(f.newSignature)
				if tc.policy.replaceSameType {
					want = digestList(f.newSignature, f.oldSBOM, f.sameSBOM, f.oldOther)
				}
				if got := f.listed(t, f.image); !slices.Equal(got, want) {
					t.Errorf("referrers after successful load: got %v, want %v", got, want)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("expected %q, got %v", tc.wantErr, err)
			} else if tc.wantErr == missingLoader && !strings.Contains(err.Error(), "loading image via docker") {
				t.Errorf("expected stream execution failure after preparation, got %v", err)
			}
			if got := f.listed(t, f.image); !slices.Equal(got, before) {
				t.Errorf("referrers changed after rejected load: got %v, want %v", got, before)
			}
			if n := writes.Load(); n != 0 {
				t.Errorf("registry mutations despite load failure: %d", n)
			}
		})
	}
}

func checkLoadedTags(t *testing.T, dir string, want []string) {
	t.Helper()
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, file := range files {
		data, err := os.ReadFile(filepath.Join(dir, file.Name()))
		if err != nil {
			t.Fatal(err)
		}
		var entries []struct{ RepoTags []string }
		if err := json.Unmarshal(tarFile(t, data, "manifest.json"), &entries); err != nil || len(entries) != 1 || len(entries[0].RepoTags) != 1 {
			t.Fatalf("expected one tagged image per load, got %v: %v", entries, err)
		}
		got = append(got, entries[0].RepoTags[0])
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("loader invocations = %v, want exactly one per tag %v", got, want)
	}
}
