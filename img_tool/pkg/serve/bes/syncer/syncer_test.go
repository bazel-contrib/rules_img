package syncer

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/bazel-contrib/rules_img/img_tool/pkg/api"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/auth/protohelper"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/cas"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/registryopts"
)

type contextRecordingCAS struct {
	contexts []context.Context
	data     []byte
}

func (c *contextRecordingCAS) ReadBlob(ctx context.Context, _ cas.Digest) ([]byte, error) {
	c.contexts = append(c.contexts, ctx)
	return append([]byte(nil), c.data...), nil
}

func (c *contextRecordingCAS) ReaderForBlob(ctx context.Context, _ cas.Digest) (io.ReadCloser, error) {
	c.contexts = append(c.contexts, ctx)
	return io.NopCloser(bytes.NewReader(c.data)), nil
}

func (c *contextRecordingCAS) ReaderForBlobs(ctx context.Context, _ []cas.Digest) (io.ReadCloser, error) {
	c.contexts = append(c.contexts, ctx)
	return io.NopCloser(bytes.NewReader(c.data)), nil
}

func TestLazyCASObjectsPreserveCommitContext(t *testing.T) {
	ctx := protohelper.WithRequestMetadata(context.Background(), protohelper.RequestMetadata{
		ToolInvocationID: "invocation",
		ActionID:         "rules_img:bes:target",
		ActionMnemonic:   "ImgBESCommit",
		TargetID:         "//images:app",
	})
	digest := v1.Hash{Algorithm: "sha256", Hex: strings.Repeat("a", 64)}
	descriptor := v1.Descriptor{Digest: digest, Size: 2, MediaType: types.OCIConfigJSON}

	tests := []struct {
		name string
		run  func(*Syncer) error
	}{
		{
			name: "image config",
			run: func(s *Syncer) error {
				img := &casImage{syncer: s, ctx: ctx, manifest: &v1.Manifest{Config: descriptor}}
				_, err := img.RawConfigFile()
				return err
			},
		},
		{
			name: "index child manifest",
			run: func(s *Syncer) error {
				idx := &casIndex{syncer: s, ctx: ctx, index: &v1.IndexManifest{Manifests: []v1.Descriptor{descriptor}}}
				_, err := idx.Image(digest)
				return err
			},
		},
		{
			name: "streaming layer",
			run: func(s *Syncer) error {
				layer := &casStreamingLayer{syncer: s, ctx: ctx, desc: api.Descriptor{Digest: "sha256:" + strings.Repeat("a", 64), Size: 2}}
				r, err := layer.Compressed()
				if err == nil {
					err = r.Close()
				}
				return err
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			recorder := &contextRecordingCAS{data: []byte("{}")}
			s := &Syncer{casClient: recorder, metadataCache: make(map[string][]byte)}
			if err := tc.run(s); err != nil {
				t.Fatal(err)
			}
			if len(recorder.contexts) != 1 {
				t.Fatalf("CAS received %d contexts, want 1", len(recorder.contexts))
			}
			got, ok := protohelper.RequestMetadataFromContext(recorder.contexts[0])
			if !ok || got.ToolInvocationID != "invocation" || got.ActionID != "rules_img:bes:target" {
				t.Errorf("CAS request metadata = %+v, present=%v", got, ok)
			}
		})
	}
}

type registryTagTransport func(*http.Request) (*http.Response, error)

func (f registryTagTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestCommitRegistryTagPreservesSingleLabelHost(t *testing.T) {
	// Use the in-memory transport even if the caller uses an insecure registry.
	if registryopts.Insecure() {
		registryopts.SetInsecure(false)
		t.Cleanup(func() { registryopts.SetInsecure(true) })
	}
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	t.Setenv("REGISTRY_AUTH_FILE", "")
	t.Setenv("IMG_DOCKER_CONFIG_INLINE", `{"auths":{}}`)
	t.Setenv("IMG_REGISTRY_RETRY_MAX_ATTEMPTS", "1")

	const host, repo, tag = "localregistry", "team/example", "test"
	const manifest = `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[]}`
	digest, _, err := v1.SHA256(strings.NewReader(manifest))
	if err != nil {
		t.Fatal(err)
	}
	old := remote.DefaultTransport
	t.Cleanup(func() { remote.DefaultTransport = old })
	const path = "/v2/" + repo + "/manifests/"
	var gets, puts int
	remote.DefaultTransport = registryTagTransport(func(r *http.Request) (*http.Response, error) {
		if r.Body != nil {
			defer r.Body.Close()
		}
		if r.URL.Host != host || r.Header.Get("Authorization") != "" {
			return nil, fmt.Errorf("unexpected registry host (%s) or authorization header", r.URL.Host)
		}
		w := httptest.NewRecorder()
		switch r.Method + " " + r.URL.Path {
		case "GET /v2/":
			w.WriteHeader(http.StatusOK)
		case "GET " + path + digest.String():
			gets++
			w.Header().Set("Docker-Content-Digest", digest.String())
			w.Header().Set("Content-Type", string(types.OCIImageIndex))
			w.WriteString(manifest)
		case "PUT " + path + tag:
			puts++
			data, err := io.ReadAll(r.Body)
			if err != nil || string(data) != manifest || r.Header.Get("Content-Type") != string(types.OCIImageIndex) {
				return nil, fmt.Errorf("tag PUT did not preserve the manifest and media type")
			}
			w.WriteHeader(http.StatusCreated)
		default:
			return nil, fmt.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		return w.Result(), nil
	})
	operation := api.IndexedRegistryTagDeployOperation{
		RegistryTagDeployOperation: api.RegistryTagDeployOperation{
			BaseCommandOperation: api.BaseCommandOperation{Root: api.Descriptor{Digest: digest.String()}},
			PushTarget:           api.PushTarget{Registry: host, Repository: repo, Tags: []string{tag}},
		},
	}
	s := &Syncer{uploadedTags: make(map[string]string)}
	if err := s.commitRegistryTag(t.Context(), operation); err != nil {
		t.Fatal(err)
	}
	if gets != 1 || puts != 1 {
		t.Fatalf("manifest GETs = %d, tag PUTs = %d; want one each", gets, puts)
	}
}
