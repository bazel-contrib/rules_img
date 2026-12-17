package load

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/bazel-contrib/rules_img/img_tool/pkg/api"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/containerd"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func indexedLoadOp(registry, repository string, tags []string) api.IndexedLoadDeployOperation {
	return api.IndexedLoadDeployOperation{
		LoadDeployOperation: api.LoadDeployOperation{
			Registry:   registry,
			Repository: repository,
			Tags:       tags,
			Daemon:     "docker",
		},
	}
}

func TestLoaderTags(t *testing.T) {
	for _, tc := range []struct {
		name      string
		op        api.IndexedLoadDeployOperation
		extraTags []string
		want      []string
	}{
		{
			name: "backwards-compatible full references",
			op:   indexedLoadOp("", "", []string{"my-app:latest", "my-app:v1"}),
			want: []string{"my-app:latest", "my-app:v1"},
		},
		{
			name: "registry and repository reconstruct names",
			op:   indexedLoadOp("gcr.io", "proj/app", []string{"latest", "v1"}),
			want: []string{"gcr.io/proj/app:latest", "gcr.io/proj/app:v1"},
		},
		{
			name:      "extra tags are treated as full references",
			op:        indexedLoadOp("gcr.io", "proj/app", []string{"latest"}),
			extraTags: []string{"local/name:dev"},
			want:      []string{"gcr.io/proj/app:latest", "local/name:dev"},
		},
		{
			name:      "split mode duplicate with extra tag is removed",
			op:        indexedLoadOp("gcr.io", "proj/app", []string{"latest"}),
			extraTags: []string{"gcr.io/proj/app:latest"},
			want:      []string{"gcr.io/proj/app:latest"},
		},
		{
			name:      "duplicates removed and sorted",
			op:        indexedLoadOp("", "", []string{"bb:2", "aa:1"}),
			extraTags: []string{"aa:1"},
			want:      []string{"aa:1", "bb:2"},
		},
		{
			name: "registry with port keeps its port",
			op:   indexedLoadOp("docker.mycompany.tld:1234", "foo", []string{"latest"}),
			want: []string{"docker.mycompany.tld:1234/foo:latest"},
		},
		{
			name: "full reference with a port is used verbatim",
			op:   indexedLoadOp("", "", []string{"docker.mycompany.tld:1234/foo:latest"}),
			want: []string{"docker.mycompany.tld:1234/foo:latest"},
		},
		{
			name:      "no registry is invented for short names",
			op:        indexedLoadOp("", "", []string{"my-app:latest"}),
			extraTags: []string{"localhost:5000/my-app:dev"},
			want:      []string{"localhost:5000/my-app:dev", "my-app:latest"},
		},
		{
			name: "untagged reference gets the default tag",
			op:   indexedLoadOp("", "", []string{"my-app"}),
			want: []string{"my-app:latest"},
		},
		{
			name: "default tag deduplicates against the explicit one",
			op:   indexedLoadOp("", "", []string{"my-app", "my-app:latest"}),
			want: []string{"my-app:latest"},
		},
		{
			name: "digest reference is preserved",
			op:   indexedLoadOp("", "", []string{"my-app@sha256:" + strings.Repeat("a", 64)}),
			want: []string{"my-app@sha256:" + strings.Repeat("a", 64)},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := &loader{extraTags: tc.extraTags}
			got, err := l.tags(tc.op)
			if err != nil {
				t.Fatalf("tags() returned error: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("tags() = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestLoaderTagsInvalidReference covers references that cannot name an image:
// they are reported instead of being handed to a daemon.
func TestLoaderTagsInvalidReference(t *testing.T) {
	for _, tc := range []struct {
		name      string
		op        api.IndexedLoadDeployOperation
		extraTags []string
	}{
		{
			name: "uppercase repository",
			op:   indexedLoadOp("", "", []string{"MyApp:latest"}),
		},
		{
			name: "tag expanded to the empty string",
			op:   indexedLoadOp("gcr.io", "proj/app", []string{""}),
		},
		{
			name: "registry is not a valid host",
			op:   indexedLoadOp("not a host", "proj/app", []string{"latest"}),
		},
		{
			name:      "invalid extra tag",
			op:        indexedLoadOp("gcr.io", "proj/app", []string{"latest"}),
			extraTags: []string{"gcr.io/proj/app:no spaces allowed"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := &loader{extraTags: tc.extraTags}
			got, err := l.tags(tc.op)
			if err == nil {
				t.Fatalf("tags() = %v, want error", got)
			}
		})
	}
}

// TestLoaderTagsDoesNotMutateOp guards against aliasing the operation's Tags
// backing array when appending extra tags.
func TestLoaderTagsDoesNotMutateOp(t *testing.T) {
	op := indexedLoadOp("", "", []string{"my-app:latest"})
	l := &loader{extraTags: []string{"extra:tag"}}
	if _, err := l.tags(op); err != nil {
		t.Fatalf("tags() returned error: %v", err)
	}
	if !reflect.DeepEqual(op.Tags, []string{"my-app:latest"}) {
		t.Fatalf("tags() mutated op.Tags: %v", op.Tags)
	}
}

// TestLoaderTagsWithOverridesDoesNotMutateOp guards against aliasing the
// operation's Tags backing array in split mode when overrides are applied.
func TestLoaderTagsWithOverridesDoesNotMutateOp(t *testing.T) {
	op := indexedLoadOp("gcr.io", "proj/app", []string{"latest"})
	l := &loader{overrideRegistry: "reg.example.com", overrideRepository: "team/app"}
	if _, err := l.tags(op); err != nil {
		t.Fatalf("tags() returned error: %v", err)
	}
	if !reflect.DeepEqual(op.Tags, []string{"latest"}) {
		t.Fatalf("tags() mutated op.Tags: %v", op.Tags)
	}
}

func TestLoaderTagsWithOverrides(t *testing.T) {
	for _, tc := range []struct {
		name               string
		op                 api.IndexedLoadDeployOperation
		overrideRegistry   string
		overrideRepository string
		want               []string
	}{
		{
			name:               "both overrides in split mode",
			op:                 indexedLoadOp("gcr.io", "proj/app", []string{"latest"}),
			overrideRegistry:   "reg.example.com",
			overrideRepository: "team/app",
			want:               []string{"reg.example.com/team/app:latest"},
		},
		{
			name:             "registry-only override in split mode",
			op:               indexedLoadOp("gcr.io", "proj/app", []string{"latest", "v1"}),
			overrideRegistry: "reg.example.com",
			want:             []string{"reg.example.com/proj/app:latest", "reg.example.com/proj/app:v1"},
		},
		{
			name:               "repository-only override in split mode",
			op:                 indexedLoadOp("gcr.io", "proj/app", []string{"latest"}),
			overrideRepository: "team/app",
			want:               []string{"gcr.io/team/app:latest"},
		},
		{
			name:               "overrides ignored in rules_oci fallback (empty registry/repository)",
			op:                 indexedLoadOp("", "", []string{"my-app:latest"}),
			overrideRegistry:   "reg.example.com",
			overrideRepository: "team/app",
			want:               []string{"my-app:latest"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := &loader{overrideRegistry: tc.overrideRegistry, overrideRepository: tc.overrideRepository}
			got, err := l.tags(tc.op)
			if err != nil {
				t.Fatalf("tags() returned error: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("tags() = %v, want %v", got, tc.want)
			}
		})
	}
}

type recordingImageService struct {
	created []string
	updated []string
}

func (s *recordingImageService) Create(_ context.Context, img containerd.Image) (containerd.Image, error) {
	s.created = append(s.created, img.Name)
	return containerd.Image{}, status.Error(codes.AlreadyExists, "exists")
}

func (s *recordingImageService) Update(_ context.Context, img containerd.Image, _ ...string) (containerd.Image, error) {
	s.updated = append(s.updated, img.Name)
	return img, nil
}

func TestContainerdKeepsRequestedDaemonNames(t *testing.T) {
	vfs := newTestVFS(t)
	l := NewBuilder(vfs).Build()
	tasks := newTaskSet(vfs, nil)
	for _, daemon := range []string{"docker", "containerd"} {
		op := indexedLoadOp("", "", []string{"demo:dev"})
		op.Daemon = daemon
		op.RootKind = "manifest"
		op.Root = api.Descriptor{Digest: vfs.manifestHash.String()}
		if err := tasks.addOperation(op, true); err != nil {
			t.Fatal(err)
		}
	}
	// Both operations share one transfer of the manifest, config and layer.
	if n := len(tasks.blobs("containerd")); n != 3 {
		t.Fatalf("got %d blobs, want 3", n)
	}
	service := &recordingImageService{}
	for _, op := range tasks.operations("containerd") {
		tags, err := l.loadContainerd(context.Background(), service, op)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(tags, []string{"demo:dev"}) {
			t.Errorf("returned tags = %v", tags)
		}
	}
	want := []string{"docker.io/library/demo:dev", "demo:dev"}
	if !reflect.DeepEqual(service.created, want) || !reflect.DeepEqual(service.updated, want) {
		t.Errorf("Create = %v, Update = %v, want %v", service.created, service.updated, want)
	}
}

func TestValidateContainerdBindings(t *testing.T) {
	const key = "docker.io/library/demo:dev"
	docker := func(tags ...string) api.IndexedLoadDeployOperation {
		return indexedLoadOp("", "", tags)
	}
	direct := func(tag string) api.IndexedLoadDeployOperation {
		op := docker(tag)
		op.Daemon = "containerd"
		return op
	}
	for _, tc := range []struct {
		name          string
		first, second api.IndexedLoadDeployOperation
		loader        *loader
		conflict      string // effective name, empty if allowed
	}{
		{"Docker aliases", docker("alpha:dev", "demo:dev"), docker(key), &loader{}, key},
		{"mixed aliases", docker("team/demo"), direct("docker.io/team/demo:latest"), &loader{}, "docker.io/team/demo:latest"},
		{"same spelling, distinct keys", docker("demo:dev"), direct("demo:dev"), &loader{}, ""},
		{"explicit containerd stays literal", direct("demo:dev"), direct(key), &loader{}, ""},
		{"explicit containerd updates", direct(key), direct(key), &loader{}, ""},
		{"runtime tag", docker("first:dev"), docker("second:dev"), &loader{extraTags: []string{"demo:dev"}}, key},
		{
			"registry override", indexedLoadOp("registry.example", "demo", []string{"dev"}), direct(key),
			&loader{overrideRegistry: "docker.io"}, key,
		},
		{
			"repository override", indexedLoadOp("registry.example", "old", []string{"dev"}), docker("registry.example/team/demo:dev"),
			&loader{overrideRepository: "team/demo"}, "registry.example/team/demo:dev",
		},
		{
			"overrides separate same names", indexedLoadOp("docker.io", "library/demo", []string{"dev"}), direct(key),
			&loader{overrideRegistry: "registry.example", overrideRepository: "team/demo"}, "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := tc.loader
			a, b := tc.first, tc.second
			a.RootKind, b.RootKind = "manifest", "manifest"
			a.Root.Digest = "sha256:" + strings.Repeat("a", 64)
			b.Root.Digest = "sha256:" + strings.Repeat("b", 64)
			for _, ops := range [][]api.IndexedLoadDeployOperation{{a, b}, {b, a}} {
				err := l.validateContainerdBindings(ops)
				if tc.conflict == "" && err != nil {
					t.Fatalf("unexpected conflict: %v", err)
				}
				if tc.conflict != "" {
					for _, want := range []string{tc.conflict, a.Root.Digest, b.Root.Digest} {
						if err == nil || !strings.Contains(err.Error(), want) {
							t.Fatalf("validateContainerdBindings() = %v, want error containing %q", err, want)
						}
					}
				}
				ops[1].Root.Digest = ops[0].Root.Digest
				if err := l.validateContainerdBindings(ops); err != nil {
					t.Fatalf("same digest: %v", err)
				}
			}
		})
	}
}
