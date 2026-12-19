package deploy

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/bazel-contrib/rules_img/img_tool/pkg/api"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/persistentworker"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/registryopts"
)

// Exercise both entry points against a registry that requires source pull scope
// for mounts, without challenging for the missing scope on a failed mount.
func TestDeployRegistryOverrideCrossMount(t *testing.T) {
	const public = "registry.example.com"
	const private = "registry-internal.example.com"
	for _, worker := range []bool{false, true} {
		for _, tc := range []struct {
			name, override, hintRegistry string
			separateRegistry, mixedDedup bool
			wantReads, wantMounts        int
		}{
			{name: "same host", hintRegistry: public, wantMounts: 1},
			{name: "alias override", override: private, hintRegistry: public, wantMounts: 1},
			{name: "mixed dedup", override: private, hintRegistry: public, mixedDedup: true, wantMounts: 1},
			{name: "unrelated hint", override: private, hintRegistry: "other.example.com", wantReads: 1},
			{name: "different registry fallback", override: private, hintRegistry: public, separateRegistry: true, wantReads: 1},
		} {
			t.Run(fmt.Sprintf("worker=%t/%s", worker, tc.name), func(t *testing.T) {
				for _, key := range []string{"IMG_REGISTRY_GATEWAY", "IMG_REGISTRY_PUSH_GATEWAY", "IMG_REGISTRY_PULL_GATEWAY", "IMG_REAPI_ENDPOINT", "IMG_DISK_CACHE", "IMG_CAS_CACHE"} {
					t.Setenv(key, "")
				}
				layoutDirs, dm, images := buildSharedLayerLayouts(t, public, 2, 0)
				baseDigest := images.unique[0]
				const baseRepository = "team/base"
				for i, raw := range dm.Operations {
					var op api.PushDeployOperation
					if err := json.Unmarshal(raw, &op); err != nil {
						t.Fatal(err)
					}
					op.DeduplicatedPush = api.DeduplicatedPushDisabled
					if i == 0 {
						op.CrossMountHint = &api.CrossMountSource{Registry: tc.hintRegistry, Repository: baseRepository}
						op.Manifests[0].LayerBlobs[0].Sources = []api.LayerSource{{Registry: public, Repository: baseRepository}}
					} else if tc.mixedDedup {
						op.DeduplicatedPush = api.DeduplicatedPushEnabled
					}
					var err error
					dm.Operations[i], err = json.Marshal(op)
					if err != nil {
						t.Fatal(err)
					}
				}
				// The base blob is remote-only: a refused mount must download it from
				// the original public host, even if --registry names a different one.
				if err := os.Remove(filepath.Join(layoutDirs[0], "blobs", "sha256", strings.TrimPrefix(baseDigest, "sha256:"))); err != nil {
					t.Fatal(err)
				}
				source := newNaiveRegistry()
				source.putBlob(baseRepository, baseDigest, images.blobs[strings.TrimPrefix(baseDigest, "sha256:")])
				destination := source
				if tc.separateRegistry {
					destination = newNaiveRegistry()
				}
				var sourceReads atomic.Int32
				var mu sync.Mutex
				tokens := map[string]string{}
				transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
					w := httptest.NewRecorder()
					if req.URL.Path == "/token" {
						mu.Lock()
						token := fmt.Sprintf("token-%d", len(tokens))
						tokens[token] = strings.Join(req.URL.Query()["scope"], " ")
						mu.Unlock()
						w.Header().Set("Content-Type", "application/json")
						json.NewEncoder(w).Encode(map[string]any{"token": token, "expires_in": 3600})
					} else if req.URL.Path == "/v2/" || req.URL.Path == "/v2" {
						w.Header().Set("WWW-Authenticate", `Bearer realm="https://`+req.URL.Host+`/token",service="registry"`)
						w.WriteHeader(http.StatusUnauthorized)
					} else {
						from := req.URL.Query().Get("from")
						mu.Lock()
						scopes := tokens[strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")]
						mu.Unlock()
						if req.Method == http.MethodPost && from != "" && !slices.Contains(strings.Fields(scopes), "repository:"+from+":pull") {
							w.Header().Set("Content-Type", "application/json")
							w.WriteHeader(http.StatusUnauthorized)
							io.WriteString(w, `{"errors":[{"code":"UNAUTHORIZED","message":"source pull scope missing"}]}`)
						} else {
							if req.Method == http.MethodGet && req.URL.Host == public && req.URL.Path == "/v2/"+baseRepository+"/blobs/"+baseDigest {
								sourceReads.Add(1)
							}
							switch req.URL.Host {
							case public:
								return source.transport().RoundTrip(req)
							case private:
								return destination.transport().RoundTrip(req)
							default:
								return nil, fmt.Errorf("unexpected registry %s", req.URL.Host)
							}
						}
					}
					resp := w.Result()
					resp.Request = req
					return resp, nil
				})
				originalTransport := remote.DefaultTransport
				remote.DefaultTransport = transport
				t.Cleanup(func() { remote.DefaultTransport = originalTransport })
				rawRequest, err := json.Marshal(dm)
				if err != nil {
					t.Fatal(err)
				}
				if worker {
					requestFile := filepath.Join(t.TempDir(), "deploy.json")
					if err := os.WriteFile(requestFile, rawRequest, 0600); err != nil {
						t.Fatal(err)
					}
					h, err := newDeployWorkerHandler(context.Background(), 1, "", dedupFlags{}, "none")
					if err != nil {
						t.Fatal(err)
					}
					defer h.Close()
					args := []string{"--request-file=" + requestFile}
					if tc.override != "" {
						args = append(args, "--registry="+tc.override)
					}
					for _, dir := range layoutDirs {
						args = append(args, "--oci-layout="+dir)
					}
					response := h.HandleRequest(context.Background(), persistentworker.WorkRequest{Arguments: args})
					if response.ExitCode != 0 {
						t.Fatalf("worker: %s", response.Output)
					}
				} else {
					if err := DeployWithExtras(context.Background(), rawRequest, DeployOptions{Jobs: 1, OverrideRegistry: tc.override, OCILayouts: layoutDirs}); err != nil {
						t.Fatal(err)
					}
				}
				if got := int(sourceReads.Load()); got != tc.wantReads {
					t.Errorf("base downloads = %d, want %d", got, tc.wantReads)
				}
				if got := destination.countBlobPuts(baseDigest); got != tc.wantReads {
					t.Errorf("base uploads = %d, want %d", got, tc.wantReads)
				}
				if got := len(destination.mounts); got != tc.wantMounts {
					t.Errorf("mounts = %d, want %d", got, tc.wantMounts)
				}
				if !destination.hasBlob(images.repositories[0], baseDigest) {
					t.Error("destination is missing the base blob")
				}
				destination.assertMountsCarryNoOrigin(t)
			})
		}
	}
}

// Explicit single-label hosts are valid for registry I/O, but not for sinks:
// there the same spelling could be read as a Docker Hub namespace.
func TestDeploySerializedRegistry(t *testing.T) {
	for _, key := range []string{"IMG_REGISTRY_GATEWAY", "IMG_REGISTRY_PUSH_GATEWAY", "IMG_REGISTRY_PULL_GATEWAY", "IMG_REAPI_ENDPOINT", "IMG_DISK_CACHE", "IMG_CAS_CACHE"} {
		t.Setenv(key, "")
	}
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	layout, dm := buildLayoutAndManifest(t, "registry.example", "team/first", []string{"first"})
	var op api.PushDeployOperation
	if err := json.Unmarshal(dm.Operations[0], &op); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, command, registry, repository  string
		overrideRegistry, overrideRepository string
		afterPush, reject                    bool
	}{
		{"invalid later load", "load", "", "", "", "", true, true},
		{"invalid later push", "push", "bad host", "app", "", "", true, true},
		{"invalid later tag", "registry_tag", "registry.example", "bad:path", "", "", true, true},
		{"later push", "push", "registry", "team/app", "", "", true, true},
		{"later tag", "registry_tag", "registry", "app", "", "", true, true},
		{"push override", "push", "registry.example", "app", "mirror", "", false, true},
		{"tag override", "registry_tag", "registry.example", "app", "mirror", "", false, true},
		{"missing host", "push", "", "app", "", "", false, true},
		{"registry prefix", "push", "registry.example/team", "app", "", "", false, false},
		{"missing repository", "push", "registry.example", "", "", "", false, true},
		{"invalid repository override", "push", "registry.example", "app", "", "app:tag", false, true},
		{"valid override", "push", "registry", "bad:tag", "mirror:5000", "team/app", false, false},
		{"valid tag override", "registry_tag", "registry", "team/app", "localhost", "", true, false},
		{"uppercase bare host", "push", "Registry", "team/app", "", "", false, true},
		{"localhost", "push", "localhost", "app", "", "", false, false},
		{"port", "push", "registry:5000", "app", "", "", false, false},
		{"hub", "push", "docker.io", "app", "", "", false, false},
		{"hub canonical", "push", "index.docker.io", "library/app", "", "", false, false},
		{"dotted path", "push", "registry.example", "team.example/app", "", "", false, false},
		{"local name", "load", "local", "app", "", "", false, true},
		{"local override", "load", "registry.example", "app", "local", "", false, true},
		{"verbatim load", "load", "", "", "local", "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := dm
			target := op
			target.Command = tc.command
			target.PushTarget = api.PushTarget{Registry: tc.registry, Repository: tc.repository, Tags: []string{"second"}}
			if tc.name == "invalid later load" {
				target.Tags = []string{"bad name:dev"}
			}
			data, err := json.Marshal(target)
			if err != nil {
				t.Fatal(err)
			}
			req.Operations = []json.RawMessage{data}
			if tc.afterPush {
				req.Operations = []json.RawMessage{dm.Operations[0], data}
				req.Settings.BlobRepository = "team/staging"
			}
			raw, err := json.Marshal(req)
			if err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(t.TempDir(), "deploy.json")
			if err := os.WriteFile(file, raw, 0600); err != nil {
				t.Fatal(err)
			}
			want := fmt.Sprintf("%s operation %d", tc.command, len(req.Operations)-1)
			if strings.HasPrefix(tc.name, "invalid later") {
				t.Run("before registry I/O", func(t *testing.T) {
					// Exercise the non-sink path with staging and referrer removal enabled.
					isolateDeployTransport(t)
					remote.DefaultTransport = roundTripFunc(func(*http.Request) (*http.Response, error) {
						t.Error("unexpected registry request")
						return nil, fmt.Errorf("unexpected registry request")
					})
					err := DeployWithExtras(t.Context(), raw, DeployOptions{Jobs: 1, OCILayouts: []string{layout}, Referrers: referrerPolicy{clear: true}})
					if err == nil || !strings.Contains(err.Error(), want) {
						t.Errorf("got %v, want error for %s", err, want)
					}
					h, err := newDeployWorkerHandler(t.Context(), 1, "", dedupFlags{}, "none")
					if err != nil {
						t.Fatal(err)
					}
					defer h.Close()
					_, err = h.processRequest(t.Context(), persistentworker.WorkRequest{Arguments: []string{"--request-file=" + file, "--oci-layout=" + layout}})
					if err == nil || !strings.Contains(err.Error(), want) {
						t.Errorf("worker got %v, want error for %s", err, want)
					}
				})
			}
			for _, mode := range []string{"one-shot", "worker", "global"} {
				t.Run(mode, func(t *testing.T) {
					out := filepath.Join(t.TempDir(), "out")
					var err error
					if mode == "one-shot" {
						err = DeployWithExtras(t.Context(), raw, DeployOptions{Jobs: 1, OCILayouts: []string{layout},
							OverrideRegistry: tc.overrideRegistry, OverrideRepository: tc.overrideRepository, Sink: "oci-tar:" + out})
					} else {
						args := []string{"--request-file=" + file, "--oci-layout=" + layout, "--registry=" + tc.overrideRegistry, "--repository=" + tc.overrideRepository}
						var global string
						if mode == "global" {
							// The distribution sink uses host:port as a directory, invalid on Windows.
							global = "oci:" + out
						} else {
							args = append(args, "--sink=oci-tar:"+out)
						}
						h, initErr := newDeployWorkerHandler(t.Context(), 1, global, dedupFlags{}, "none")
						if initErr != nil {
							t.Fatal(initErr)
						}
						defer h.Close()
						_, err = h.processRequest(t.Context(), persistentworker.WorkRequest{Arguments: args})
					}
					if tc.reject {
						if err == nil || !strings.Contains(err.Error(), want) || (tc.command != "load" && !strings.Contains(err.Error(), "registry")) {
							t.Errorf("got %v, want validation error for %s", err, want)
						}
					} else if err != nil {
						t.Fatal(err)
					}
					if mode != "global" {
						_, err := os.Stat(out)
						if (tc.reject && !os.IsNotExist(err)) || (!tc.reject && err != nil) {
							t.Errorf("stat tar sink (reject=%v): %v", tc.reject, err)
						}
						return
					}

					if tc.reject {
						checkRegistryIndex(t, out, "")
						return
					}
					registry := cmp.Or(tc.overrideRegistry, tc.registry)
					repo := cmp.Or(tc.overrideRepository, tc.repository)
					wantRef := "second:latest" // a verbatim load without a tag
					if registry != "" && repo != "" {
						wantRef = registry + "/" + repo + ":second"
					}
					checkRegistryIndex(t, out, wantRef)
				})
			}
		})
	}
}

func checkRegistryIndex(t *testing.T, out, wantRef string) {
	t.Helper()
	// A global OCI sink creates an empty layout at worker startup.
	data, err := os.ReadFile(filepath.Join(out, "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	var index v1.IndexManifest
	if err := json.Unmarshal(data, &index); err != nil {
		t.Fatal(err)
	}
	if wantRef == "" {
		blobs, err := os.ReadDir(filepath.Join(out, "blobs", "sha256"))
		if err != nil || len(blobs) != 0 || len(index.Manifests) != 0 {
			t.Errorf("want empty sink, got %d blobs, %d manifests: %v", len(blobs), len(index.Manifests), err)
		}
		return
	}
	if !slices.ContainsFunc(index.Manifests, func(d v1.Descriptor) bool {
		return d.Annotations[api.AnnotationOCIImageRefName] == wantRef
	}) {
		t.Errorf("missing destination %q in OCI index", wantRef)
	}
}

func isolateDeployTransport(t *testing.T) {
	t.Helper()
	for _, key := range []string{"IMG_REGISTRY_GATEWAY", "IMG_REGISTRY_PUSH_GATEWAY", "IMG_REGISTRY_PULL_GATEWAY", "IMG_REAPI_ENDPOINT", "IMG_DISK_CACHE", "IMG_CAS_CACHE", "REGISTRY_AUTH_FILE"} {
		t.Setenv(key, "")
	}
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	prev := remote.DefaultTransport
	t.Cleanup(func() { remote.DefaultTransport = prev })
	if registryopts.Insecure() {
		registryopts.SetInsecure(false)
		t.Cleanup(func() { registryopts.SetInsecure(true) })
	}
}

func TestDeployRejectsInvalidBlobRepositoryBeforeClearing(t *testing.T) {
	const invalid = "bad//stage"
	for _, tc := range []struct {
		name, staging, home, mode string
	}{
		{name: "staging", staging: invalid},
		{name: "deduplicated staging", staging: invalid, mode: api.DeduplicatedPushEnabled},
		{name: "pinned home", home: invalid, mode: api.DeduplicatedPushEnabled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateDeployTransport(t)
			f := newReferrerFixture(t)
			before := f.listed(t, f.image)
			if len(before) != 4 {
				t.Fatalf("initial referrers: %v", before)
			}
			// A plain push wouldn't populate the removal plan. Attach a replacement SBOM.
			dir, dm := buildLayoutWithSubject(t, f.repo.RegistryStr(), f.repo.RepositoryStr(), nil, &f.image)
			dm.Settings.BlobRepository = tc.staging
			dm = withDedupSettingsOnEveryOp(t, dm, tc.mode, tc.home, "")
			raw, err := json.Marshal(dm)
			if err != nil {
				t.Fatal(err)
			}
			var requests atomic.Int32
			remote.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
				requests.Add(1)
				return handlerRoundTripper{handler: f.handler}.RoundTrip(req)
			})
			err = DeployWithExtras(t.Context(), raw, DeployOptions{
				Jobs: 1, OCILayouts: []string{dir}, Referrers: referrerPolicy{clear: true},
			})
			if err == nil || !strings.Contains(err.Error(), invalid) {
				t.Errorf("got %v, want error naming %q", err, invalid)
			}
			if got := requests.Load(); got != 0 {
				t.Errorf("deploy made %d registry requests, want none", got)
			}
			if after := f.listed(t, f.image); !slices.Equal(after, before) {
				t.Errorf("referrers changed: %v -> %v", before, after)
			}
		})
	}
}

func TestDeployStagingMountUsesRegistryPrefix(t *testing.T) {
	isolateDeployTransport(t)
	fleet := registryFleet{"registry": newNaiveRegistry(), "mirror.example": newNaiveRegistry()}
	remote.DefaultTransport = fleet.transport()

	// The same digest needs three different mount sources, including two on
	// the same host. A digest-only or host-only map would lose a prefix.
	dir, dm := buildLayoutAndManifest(t, "registry/team", "app", []string{"latest"})
	mirror := withMirroredRegistry(t, dm, "mirror.example/mirror")
	dm = withMirroredRegistry(t, dm, "registry/other")
	dm.Operations = append(dm.Operations, mirror.Operations[1])
	dm.Settings.BlobRepository = "staging"
	ops, err := dm.PushOperations()
	if err != nil {
		t.Fatal(err)
	}
	digest := ops[0].Manifests[0].LayerBlobs[0].Digest
	raw, err := json.Marshal(dm)
	if err != nil {
		t.Fatal(err)
	}
	if err := DeployWithExtras(t.Context(), raw, DeployOptions{Jobs: 2, OCILayouts: []string{dir}}); err != nil {
		t.Fatal(err)
	}

	for host, prefixes := range map[string][]string{"registry": {"team", "other"}, "mirror.example": {"mirror"}} {
		r := fleet[host]
		if got := r.countBlobPuts(digest); got != len(prefixes) {
			t.Errorf("%s: got %d uploads of %s, want one per staging repository", host, got, digest)
		}
		for _, prefix := range prefixes {
			from, dest := prefix+"/staging", prefix+"/app"
			if !slices.ContainsFunc(r.mountAttempts, func(m mountAttempt) bool {
				return m.digest == digest && m.repository == dest && m.from == from
			}) || !r.hasBlob(from, digest) || !r.hasBlob(dest, digest) {
				t.Errorf("%s: want layer mounted into %s from %s, got %+v", host, dest, from, r.mountAttempts)
			}
		}
		r.assertNoCrossRegistryMounts(t)
	}
}

func TestDeployStagingWithoutLocalLayer(t *testing.T) {
	isolateDeployTransport(t)
	reg := newNaiveRegistry()
	remote.DefaultTransport = registryFleet{"registry": reg}.transport()
	dir, dm := buildLayoutAndManifest(t, "unused.example", "app", []string{"latest"})
	dm.Settings.BlobRepository = "staging"
	dm.Settings.ForbidLayerPush = true
	ops, err := dm.PushOperations()
	if err != nil {
		t.Fatal(err)
	}
	digest := ops[0].Manifests[0].LayerBlobs[0].Digest
	path := filepath.Join(dir, "blobs", "sha256", strings.TrimPrefix(digest, "sha256:"))
	layer, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	reg.putBlob("team/staging", digest, layer)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(dm)
	if err != nil {
		t.Fatal(err)
	}
	opts := DeployOptions{Jobs: 1, OCILayouts: []string{dir}, OverrideRegistry: "registry/team/"}
	if err := DeployWithExtras(t.Context(), raw, opts); err != nil {
		t.Fatal(err)
	}
	if !reg.hasBlob("team/app", digest) || reg.countBlobPuts(digest) != 0 {
		t.Fatalf("expected a mount from the overridden registry, got %+v", reg.mountAttempts)
	}
}

// A registry destination is not a serialized Docker reference. The same host
// that is ambiguous in a sink must work for both pushes and registry_tag ops.
func TestDeployExplicitRegistry(t *testing.T) {
	isolateDeployTransport(t)
	const host = "registry"
	const repo = "team/app"
	for _, worker := range []bool{false, true} {
		for _, tc := range []struct {
			name, registry, repository string
			override                   bool
		}{
			{"configured", host, repo, false},
			{"override", host, repo, true},
			{"host slash", "registry/", repo, false},
			{"prefix slash", "registry/team/", "app", true},
		} {
			t.Run(fmt.Sprintf("worker=%t/%s", worker, tc.name), func(t *testing.T) {
				registry := newNaiveRegistry()
				remote.DefaultTransport = registryFleet{host: registry}.transport()
				configured, path, hostOverride, pathOverride := tc.registry, tc.repository, "", ""
				if tc.override {
					configured, path, hostOverride, pathOverride = "unused.example", "wrong:tag", tc.registry, tc.repository
				}
				dir, dm := buildLayoutAndManifest(t, configured, path, []string{"first"})
				var tag api.RegistryTagDeployOperation
				if err := json.Unmarshal(dm.Operations[0], &tag); err != nil {
					t.Fatal(err)
				}
				tag.Command = "registry_tag"
				tag.Tags = []string{"second"}
				data, err := json.Marshal(tag)
				if err != nil {
					t.Fatal(err)
				}
				dm.Operations = append(dm.Operations, data)
				raw, err := json.Marshal(dm)
				if err != nil {
					t.Fatal(err)
				}
				var output string
				if worker {
					req := filepath.Join(t.TempDir(), "request.json")
					if err := os.WriteFile(req, raw, 0600); err != nil {
						t.Fatal(err)
					}
					h, err := newDeployWorkerHandler(t.Context(), 1, "", dedupFlags{}, "")
					if err != nil {
						t.Fatal(err)
					}
					defer h.Close()
					output, err = h.processRequest(t.Context(), persistentworker.WorkRequest{Arguments: []string{"--request-file=" + req, "--oci-layout=" + dir, "--registry=" + hostOverride, "--repository=" + pathOverride}})
					if err != nil {
						t.Fatal(err)
					}
				} else {
					file, err := os.CreateTemp(t.TempDir(), "stdout")
					if err != nil {
						t.Fatal(err)
					}
					defer file.Close()
					prev := os.Stdout
					defer func() { os.Stdout = prev }()
					os.Stdout = file
					if err := DeployWithExtras(t.Context(), raw, DeployOptions{Jobs: 1, OCILayouts: []string{dir}, OverrideRegistry: hostOverride, OverrideRepository: pathOverride}); err != nil {
						t.Fatal(err)
					}
					data, err := os.ReadFile(file.Name())
					if err != nil {
						t.Fatal(err)
					}
					output = string(data)
				}
				base := host + "/" + repo
				want := []string{base + "@" + tag.Root.Digest, base + ":first", base + ":second"}
				if got := lines(output); !slices.Equal(got, want) {
					t.Errorf("reported %q, want %q", got, want)
				}
				for _, key := range []string{"first", "second"} {
					if got, ok := registry.storedManifestFor(repo, key); !ok || got.digest != tag.Root.Digest {
						t.Errorf("missing %s/%s:%s at %s", host, repo, key, tag.Root.Digest)
					}
				}
			})
		}
	}
}
