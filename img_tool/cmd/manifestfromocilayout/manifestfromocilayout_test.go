package manifestfromocilayout

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	specv1 "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/bazel-contrib/rules_img/img_tool/pkg/imagearchive/archivetest"
)

func runConvert(t *testing.T, dir, arch, declared string) error {
	t.Helper()
	srcDir = dir
	operatingSystem, architecture, variant = "linux", arch, declared
	layerMediaTypes = newIndexedStringFlag()
	out := t.TempDir()
	manifestOutput = filepath.Join(out, "manifest.json")
	configOutput = filepath.Join(out, "config.json")
	descriptorOutput = filepath.Join(out, "descriptor.json")
	digestOutput = filepath.Join(out, "digest")
	return processOCILayout()
}

func TestConfigVariantWithoutDescriptorPlatform(t *testing.T) {
	for _, tt := range []struct {
		arch, config, declared string
		wantErr                bool
	}{
		{"arm64", "v9", "v8", true},
		{"arm64", "v8.6", "v9", true},
		{"arm64", "v8.5", "v9", false},
		{"arm64", "v8.0", "v8", false},
		{"arm64", "vendor", "v8", true},
		{"arm64", "vendor", "vendor", false},
		{"arm64", "", "v8", false},
		{"arm", "v7", "", false},
		{"arm", "v7", "v6", true},
		{"amd64", "v1", "", false},
		{"amd64", "v3", "", true},
	} {
		t.Run(tt.arch+"/"+tt.config+"-as-"+tt.declared, func(t *testing.T) {
			// A single image can omit the platform in index.json. Its config
			// is then the only place to check the platform declared to Bazel.
			dir := t.TempDir()
			lp, err := layout.Write(dir, empty.Index)
			if err != nil {
				t.Fatal(err)
			}
			if err := lp.AppendImage(archivetest.MakeImage(t, "linux", tt.arch, tt.config, nil)); err != nil {
				t.Fatal(err)
			}
			err = runConvert(t, dir, tt.arch, tt.declared)
			if tt.wantErr {
				if err == nil || !strings.Contains(err.Error(), "variant mismatch") {
					t.Fatalf("expected variant mismatch, got %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDescriptorVariant(t *testing.T) {
	for _, tt := range []struct {
		arch, descriptor, config, declared, wantErr string
	}{
		{"arm", "", "v7", "v7", ""},
		{"arm64", "", "v9", "v9", ""},
		{"arm", "", "v7", "v6", "config variant"},
		{"arm64", "", "v9", "v8", "config variant"},
		{"arm64", "v8", "v8", "v9", "variant mismatch"},
	} {
		t.Run(tt.arch+"/"+tt.config+"-as-"+tt.declared, func(t *testing.T) {
			img := archivetest.MakeImage(t, "linux", tt.arch, tt.config, nil)
			dir, _ := archivetest.WriteSingleOCITar(t, img, "linux", tt.arch, tt.descriptor)
			err := runConvert(t, dir, tt.arch, tt.declared)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("want error containing %q, got %v", tt.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(descriptorOutput)
			if err != nil {
				t.Fatal(err)
			}
			var desc specv1.Descriptor
			if err := json.Unmarshal(raw, &desc); err != nil {
				t.Fatal(err)
			}
			if desc.Platform == nil || desc.Platform.Variant != tt.declared {
				t.Errorf("descriptor platform = %+v, want variant %q", desc.Platform, tt.declared)
			}
		})
	}
}

func TestFindManifestPrefersExplicitVariant(t *testing.T) {
	index := specv1.Index{Manifests: []specv1.Descriptor{
		{Platform: &specv1.Platform{OS: "linux", Architecture: "arm64"}},
		{Platform: &specv1.Platform{OS: "linux", Architecture: "arm64", Variant: "v9"}},
	}}
	for variant, want := range map[string]int{"v9": 1, "v9.1": 0} {
		got, err := findManifestForPlatform(&index, "arm64", "linux", variant)
		if err != nil || got != &index.Manifests[want] {
			t.Errorf("selecting %s: got %v, %v, want manifest %d", variant, got, err, want)
		}
	}
}
