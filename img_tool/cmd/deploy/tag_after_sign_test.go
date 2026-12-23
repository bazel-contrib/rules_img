package deploy

import (
	"archive/tar"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	registryv1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/bazel-contrib/rules_img/img_tool/pkg/api"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/persistentworker"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/signer"
)

const fakeSignerEnv = "IMG_TEST_FAKE_SIGNER"

// TestMain makes the test binary act as a signer plugin when fakeSignerEnv is set.
func TestMain(m *testing.M) {
	if os.Getenv(fakeSignerEnv) != "" {
		if err := fakeSigner(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// fakeSigner reads a subject descriptor from in and writes an OCI layout tar
// containing a single signature artifact referring to it.
func fakeSigner(in io.Reader, out io.Writer) error {
	var subject registryv1.Descriptor
	if err := json.NewDecoder(in).Decode(&subject); err != nil {
		return err
	}
	config := []byte("{}")
	manifest, err := json.Marshal(registryv1.Manifest{
		SchemaVersion: 2,
		MediaType:     types.OCIManifestSchema1,
		ArtifactType:  "application/vnd.test.signature",
		Config:        registryv1.Descriptor{MediaType: "application/vnd.oci.empty.v1+json", Digest: sha256Hash(config), Size: int64(len(config))},
		Layers:        []registryv1.Descriptor{},
		Subject:       &subject,
	})
	if err != nil {
		return err
	}
	index, err := json.Marshal(registryv1.IndexManifest{
		SchemaVersion: 2,
		MediaType:     types.OCIImageIndex,
		Manifests:     []registryv1.Descriptor{{MediaType: types.OCIManifestSchema1, Digest: sha256Hash(manifest), Size: int64(len(manifest))}},
	})
	if err != nil {
		return err
	}
	tw := tar.NewWriter(out)
	for _, file := range []struct {
		name string
		data []byte
	}{
		{"oci-layout", []byte(`{"imageLayoutVersion":"1.0.0"}`)},
		{"index.json", index},
		{"blobs/sha256/" + sha256Hash(config).Hex, config},
		{"blobs/sha256/" + sha256Hash(manifest).Hex, manifest},
	} {
		if err := tw.WriteHeader(&tar.Header{Name: file.name, Mode: 0o644, Size: int64(len(file.data))}); err != nil {
			return err
		}
		if _, err := tw.Write(file.data); err != nil {
			return err
		}
	}
	return tw.Close()
}

func taggedPush(i int, sign *api.SignConfig, tags ...string) api.IndexedPushDeployOperation {
	return api.IndexedPushDeployOperation{
		I:        i,
		Strategy: "eager",
		PushDeployOperation: api.PushDeployOperation{
			BaseCommandOperation: api.BaseCommandOperation{
				Command:          "push",
				RootKind:         "index",
				Root:             api.Descriptor{Digest: "sha256:root"},
				DeduplicatedPush: api.DeduplicatedPushEnabled,
			},
			PushTarget: api.PushTarget{Registry: "registry.test", Repository: "repo", Tags: tags},
			Sign:       sign,
		},
	}
}

func referrerPush(i int, sign *api.SignConfig, tags ...string) api.IndexedPushDeployOperation {
	op := taggedPush(i, sign, tags...)
	op.Referrer = true
	return op
}

// tagOf builds a registry_tag operation that applies tags to from's manifest.
func tagOf(from api.IndexedPushDeployOperation, tags ...string) api.IndexedRegistryTagDeployOperation {
	base := from.BaseCommandOperation
	base.Command = "registry_tag"
	return api.IndexedRegistryTagDeployOperation{
		I:        from.I,
		Strategy: from.Strategy,
		RegistryTagDeployOperation: api.RegistryTagDeployOperation{
			BaseCommandOperation: base,
			PushTarget:           api.PushTarget{Registry: from.Registry, Repository: from.Repository, Tags: tags},
		},
	}
}

func TestDeferSignedTags(t *testing.T) {
	sign := &api.SignConfig{}
	childTag := tagOf(taggedPush(7, nil), "child")
	for _, tc := range []struct {
		name      string
		ops       deployOperations
		extra     []string
		force     bool
		want      deployOperations
		wantExtra []string
	}{
		{
			name:      "no signed pushes leaves ops unchanged",
			ops:       deployOperations{pushes: []api.IndexedPushDeployOperation{taggedPush(0, nil, "latest", "c1")}},
			extra:     []string{"extra"},
			want:      deployOperations{pushes: []api.IndexedPushDeployOperation{taggedPush(0, nil, "latest", "c1")}},
			wantExtra: []string{"extra"},
		},
		{
			name: "deferred tags precede existing registry_tag ops",
			ops: deployOperations{
				pushes: []api.IndexedPushDeployOperation{taggedPush(0, sign, "latest", "c1")},
				tags:   []api.IndexedRegistryTagDeployOperation{childTag},
			},
			want: deployOperations{
				pushes: []api.IndexedPushDeployOperation{taggedPush(0, sign)},
				tags:   []api.IndexedRegistryTagDeployOperation{tagOf(taggedPush(0, nil), "c1", "latest"), childTag},
			},
		},
		{
			name: "extra tags are deferred for signed pushes and kept on unsigned pushes",
			ops: deployOperations{pushes: []api.IndexedPushDeployOperation{
				taggedPush(0, sign, "c1"), taggedPush(1, nil, "c2"),
			}},
			extra: []string{"extra", "c1"},
			want: deployOperations{
				pushes: []api.IndexedPushDeployOperation{taggedPush(0, sign), taggedPush(1, nil, "c1", "c2", "extra")},
				tags:   []api.IndexedRegistryTagDeployOperation{tagOf(taggedPush(0, nil), "c1", "extra")},
			},
		},
		{
			name: "referrers keep their own tags and ignore extra tags",
			ops: deployOperations{pushes: []api.IndexedPushDeployOperation{
				taggedPush(0, sign, "c1"), referrerPush(1, sign, "sig"),
			}},
			extra: []string{"extra"},
			want: deployOperations{
				pushes: []api.IndexedPushDeployOperation{taggedPush(0, sign), referrerPush(1, sign, "sig")},
				tags:   []api.IndexedRegistryTagDeployOperation{tagOf(taggedPush(0, nil), "c1", "extra")},
			},
		},
		{
			name:  "sign_force defers all images but not referrers",
			ops:   deployOperations{pushes: []api.IndexedPushDeployOperation{taggedPush(0, nil, "c1"), referrerPush(1, nil, "sig")}},
			force: true,
			want: deployOperations{
				pushes: []api.IndexedPushDeployOperation{taggedPush(0, nil), referrerPush(1, nil, "sig")},
				tags:   []api.IndexedRegistryTagDeployOperation{tagOf(taggedPush(0, nil), "c1")},
			},
		},
		{
			name: "signed push without tags adds no registry_tag op",
			ops:  deployOperations{pushes: []api.IndexedPushDeployOperation{taggedPush(0, sign)}},
			want: deployOperations{pushes: []api.IndexedPushDeployOperation{taggedPush(0, sign)}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input, err := json.Marshal(tc.ops.pushes)
			if err != nil {
				t.Fatal(err)
			}
			got, gotExtra := deferSignedTags(tc.ops, tc.extra, tc.force)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("operations = %+v\nwant %+v", got, tc.want)
			}
			if !reflect.DeepEqual(gotExtra, tc.wantExtra) {
				t.Errorf("extra tags = %q, want %q", gotExtra, tc.wantExtra)
			}
			if now, err := json.Marshal(tc.ops.pushes); err != nil || string(now) != string(input) {
				t.Errorf("input ops were mutated: got %s, want %s (err=%v)", now, input, err)
			}
		})
	}
}

// TestDeployFailingSignatureHoldsBackTags verifies that when signing fails
// (here due to a missing sign_setting digest), required signing prevents tags
// from being written while best-effort signing still writes them.
func TestDeployFailingSignatureHoldsBackTags(t *testing.T) {
	for _, tc := range []struct {
		name     string
		sign     api.SignConfig
		wantErr  bool
		wantTags bool
	}{
		{"required", api.SignConfig{}, true, false},
		{"best effort", api.SignConfig{BestEffort: true}, false, true},
	} {
		for _, dedup := range []string{api.DeduplicatedPushDisabled, api.DeduplicatedPushEnabled} {
			for _, worker := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/dedup=%s/worker=%t", tc.name, dedup, worker), func(t *testing.T) {
					isolateDeployTransport(t)
					const host = "registry.example"
					registry := newNaiveRegistry()
					remote.DefaultTransport = registryFleet{host: registry}.transport()

					layouts, dm, images := buildSharedLayerLayouts(t, host, 2, 1)
					dm = withDedupSettingsOnEveryOp(t, dm, dedup, "", "")
					sign := tc.sign
					sign.Setting = &api.Descriptor{MediaType: api.SignSettingMediaType, Digest: "sha256:" + fmt.Sprintf("%064d", 0), Size: 1}
					raw, err := json.Marshal(withSigning(t, dm, sign))
					if err != nil {
						t.Fatal(err)
					}

					wantTags := []string{"latest"}
					if worker {
						err = deployInWorker(t, raw, layouts)
					} else {
						wantTags = append(wantTags, "extra")
						err = DeployWithExtras(t.Context(), raw, DeployOptions{Jobs: 2, OCILayouts: layouts, AdditionalTags: []string{"extra"}})
					}
					if (err != nil) != tc.wantErr {
						t.Fatalf("deploy err = %v, wantErr = %t", err, tc.wantErr)
					}

					for i, repository := range images.repositories {
						if _, ok := registry.storedManifestFor(repository, images.manifests[i]); !ok {
							t.Errorf("%s: manifest %s was not pushed", repository, images.manifests[i])
						}
						for _, tag := range wantTags {
							if _, ok := registry.storedManifestFor(repository, tag); ok != tc.wantTags {
								t.Errorf("%s:%s exists = %t, want %t", repository, tag, ok, tc.wantTags)
							}
						}
					}
					wantUploads := len(images.repositories)
					if dedup == api.DeduplicatedPushEnabled {
						wantUploads = 1
					}
					if got := registry.countBlobPuts(images.shared[0]); got != wantUploads {
						t.Errorf("shared layer uploads = %d, want %d", got, wantUploads)
					}
				})
			}
		}
	}
}

// TestDeployWritesTagsAfterSignature runs a real signing flow using a fake
// signer plugin and verifies the order in which manifests are written to the
// registry.
func TestDeployWritesTagsAfterSignature(t *testing.T) {
	for _, tc := range []struct {
		name   string
		worker bool
		// force uses --sign_force instead of a per-operation Sign config.
		force bool
		// clear enables --clear-referrers, which signs before pushing so
		// existing referrers can be removed first.
		clear bool
		// refuse makes the registry reject signature manifest uploads.
		refuse bool
	}{
		{name: "one-shot"},
		{name: "worker", worker: true},
		{name: "forced", force: true},
		{name: "clear referrers", clear: true},
		{name: "refused signature", refuse: true},
		{name: "refused forced signature", force: true, refuse: true},
		{name: "refused signature in worker", worker: true, refuse: true},
		{name: "refused signature after clearing referrers", clear: true, refuse: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateDeployTransport(t)
			const host = "registry.example"
			registry := newNaiveRegistry()
			layouts, dm, images := buildSharedLayerLayouts(t, host, 1, 1)
			dm = withDedupSettingsOnEveryOp(t, dm, api.DeduplicatedPushDisabled, "", "")
			repository, digest := images.repositories[0], images.manifests[0]

			transport := registryFleet{host: registry}.transport()
			remote.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
				_, reference, isManifest := strings.Cut(req.URL.Path, "/manifests/")
				if tc.refuse && req.Method == http.MethodPut && isManifest && strings.HasPrefix(reference, "sha256") && reference != digest {
					return &http.Response{StatusCode: http.StatusForbidden, Body: http.NoBody, Request: req}, nil
				}
				return transport.RoundTrip(req)
			})

			executable, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			setting, err := json.Marshal(signer.SignSettingConfig{SchemaVersion: 1, Mode: "command", Tool: executable, Env: map[string]string{fakeSignerEnv: "1"}})
			if err != nil {
				t.Fatal(err)
			}
			settingFile := filepath.Join(t.TempDir(), "sign_setting.json")
			if err := os.WriteFile(settingFile, setting, 0o600); err != nil {
				t.Fatal(err)
			}
			opts := DeployOptions{
				Jobs: 2, OCILayouts: layouts, SignSettingFiles: []string{settingFile}, Referrers: referrerPolicy{clear: tc.clear},
			}
			if tc.force {
				opts.SignForce, opts.DefaultSignSetting = true, settingFile
			} else {
				dm = withSigning(t, dm, api.SignConfig{
					Setting: &api.Descriptor{MediaType: api.SignSettingMediaType, Digest: sha256Hash(setting).String(), Size: int64(len(setting))},
				})
			}
			raw, err := json.Marshal(dm)
			if err != nil {
				t.Fatal(err)
			}

			if tc.worker {
				// The worker loads sign settings from its runfiles only.
				manifest := filepath.Join(t.TempDir(), "MANIFEST")
				entry := signer.SignSettingsRunfilesDir + "/setting.json " + filepath.ToSlash(settingFile) + "\n"
				if err := os.WriteFile(manifest, []byte(entry), 0o600); err != nil {
					t.Fatal(err)
				}
				t.Setenv("RUNFILES_DIR", "")
				t.Setenv("RUNFILES_MANIFEST_FILE", manifest)
				err = deployInWorker(t, raw, layouts)
			} else {
				err = DeployWithExtras(t.Context(), raw, opts)
			}
			if (err != nil) != tc.refuse {
				t.Fatalf("deploy err = %v, wantErr = %t", err, tc.refuse)
			}

			puts := registry.manifestPuts
			if len(puts) == 0 || puts[0] != repository+":"+digest {
				t.Fatalf("manifest writes = %q, want image pushed by digest first", puts)
			}
			tag := slices.Index(puts, repository+":latest")
			if tc.refuse {
				if tag != -1 {
					t.Errorf("manifest writes = %q, want no tag written when signing fails", puts)
				}
				return
			}
			// Expect the image digest first, followed by the signature (and the
			// fallback referrers index tag, since naiveRegistry has no Referrers API),
			// and finally the image tag last.
			if want := len(puts) - 1; tag != want || want < 2 {
				t.Errorf("manifest writes = %q, want image digest, signature, and then tag last", puts)
			}
		})
	}
}

// TestDeployChildTagWinsOverDeferredTag verifies that if a manifest_tags
// template expands to the same tag as an index's own tag, the child manifest
// still wins — matching the behavior when the index is unsigned.
func TestDeployChildTagWinsOverDeferredTag(t *testing.T) {
	for _, worker := range []bool{false, true} {
		t.Run(fmt.Sprintf("worker=%t", worker), func(t *testing.T) {
			isolateDeployTransport(t)
			const host = "registry.example"
			registry := newNaiveRegistry()
			remote.DefaultTransport = registryFleet{host: registry}.transport()

			layouts, dm, images := buildSharedLayerLayouts(t, host, 2, 1)
			dm = withDedupSettingsOnEveryOp(t, dm, api.DeduplicatedPushDisabled, "", "")
			dm = withSigning(t, dm, api.SignConfig{BestEffort: true})
			pushes, err := dm.PushOperations()
			if err != nil {
				t.Fatal(err)
			}
			// Use the second image to stand in for a child manifest in the first
			// image's repository.
			child := tagOf(pushes[1], "latest").RegistryTagDeployOperation
			child.Repository = images.repositories[0]
			childOp, err := json.Marshal(child)
			if err != nil {
				t.Fatal(err)
			}
			dm.Operations = append(dm.Operations, childOp)
			raw, err := json.Marshal(dm)
			if err != nil {
				t.Fatal(err)
			}

			if worker {
				err = deployInWorker(t, raw, layouts)
			} else {
				err = DeployWithExtras(t.Context(), raw, DeployOptions{Jobs: 2, OCILayouts: layouts})
			}
			if err != nil {
				t.Fatal(err)
			}

			// Deduplication must emit a single write; two concurrent writes could race.
			tag := images.repositories[0] + ":latest"
			var writes int
			for _, put := range registry.manifestPuts {
				if put == tag {
					writes++
				}
			}
			if writes != 1 {
				t.Errorf("manifest writes = %q, want %s written once", registry.manifestPuts, tag)
			}
			got, _ := registry.storedManifestFor(images.repositories[0], "latest")
			if want, _ := registry.storedManifestFor(images.repositories[1], images.manifests[1]); !reflect.DeepEqual(got, want) {
				t.Errorf("%s did not resolve to the child manifest", tag)
			}
		})
	}
}

// TestDeployWithoutJobsWritesDeferredTags verifies that --jobs=0, which the
// uploader accepts, does not block the step that writes the deferred tags.
func TestDeployWithoutJobsWritesDeferredTags(t *testing.T) {
	isolateDeployTransport(t)
	const host = "registry.example"
	registry := newNaiveRegistry()
	remote.DefaultTransport = registryFleet{host: registry}.transport()

	layouts, dm, images := buildSharedLayerLayouts(t, host, 1, 1)
	dm = withDedupSettingsOnEveryOp(t, dm, api.DeduplicatedPushDisabled, "", "")
	raw, err := json.Marshal(withSigning(t, dm, api.SignConfig{BestEffort: true}))
	if err != nil {
		t.Fatal(err)
	}

	// A blocked errgroup does not react to its context, so wait from outside.
	done := make(chan error, 1)
	go func() {
		done <- DeployWithExtras(t.Context(), raw, DeployOptions{Jobs: 0, OCILayouts: layouts})
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("deploy hangs with --jobs=0")
	}
	if _, ok := registry.storedManifestFor(images.repositories[0], "latest"); !ok {
		t.Errorf("%s:latest was not written", images.repositories[0])
	}
}

// withSigning returns a copy of dm with sign set on every push operation.
func withSigning(t *testing.T, dm api.DeployManifest, sign api.SignConfig) api.DeployManifest {
	t.Helper()
	out := dm
	out.Operations = nil
	for _, raw := range dm.Operations {
		var op api.PushDeployOperation
		if err := json.Unmarshal(raw, &op); err != nil {
			t.Fatal(err)
		}
		op.Sign = &sign
		signed, err := json.Marshal(op)
		if err != nil {
			t.Fatal(err)
		}
		out.Operations = append(out.Operations, signed)
	}
	return out
}

func deployInWorker(t *testing.T, raw []byte, layouts []string) error {
	t.Helper()
	request := filepath.Join(t.TempDir(), "request.json")
	if err := os.WriteFile(request, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := newDeployWorkerHandler(t.Context(), 2, "", dedupFlags{}, "none")
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	args := []string{"--request-file=" + request}
	for _, layout := range layouts {
		args = append(args, "--oci-layout="+layout)
	}
	_, err = h.processRequest(t.Context(), persistentworker.WorkRequest{Arguments: args})
	return err
}
