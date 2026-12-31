package manifest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	specv1 "github.com/opencontainers/image-spec/specs-go/v1"
)

func TestManifestVariant(t *testing.T) {
	tests := []struct {
		name, arch, base, target, want string
	}{
		{"arm64 default", "arm64", "", "", "v8"},
		{"newer base with default target", "arm64", "v9", "", "v9"},
		{"newer base with explicit target", "arm64", "v9", "v8", "v9"},
		{"preserve inherited spelling", "arm64", "v9.0", "v8", "v9.0"},
		{"newer target", "arm64", "v8", "v9", "v9"},
		{"normalized target", "arm64", "v8", "v9.0", "v9.0"},
		{"compatible minor", "arm64", "v8.5", "v9", "v9"},
		{"compatible minor on v9.1", "arm64", "v8.6", "v9.1", "v9.1"},
		{"incomparable minors", "arm64", "v8.6", "v9", "v9.1"},
		{"incomparable minors reversed", "arm64", "v9", "v8.6", "v9.1"},
		{"highest v8 minor", "arm64", "v8.9", "v9.2", "v9.4"},
		{"unknown base", "arm64", "vendor", "v9", "vendor"},
		{"unknown target", "arm64", "v9", "v9.99", "v9"},
		{"no base variant", "amd64", "", "custom", "custom"},
		{"no target variant", "amd64", "v3", "", "v3"},
		{"higher amd64 target", "amd64", "v2", "v4", "v4"},
		{"unknown amd64 target", "amd64", "v2", "v99", "v2"},
		{"higher arm base", "arm", "v7", "v6", "v7"},
		{"higher arm target", "arm", "v6", "v7", "v7"},
		{"implicit arm target with v6 base", "arm", "v6", "", "v7"},
		{"implicit arm target with v7 base", "arm", "v7", "", "v7"},
		{"implicit arm target with v8 base", "arm", "v8", "", "v8"},
		{"implicit arm target without a base variant", "arm", "", "", ""},
		{"unknown arm target", "arm", "v6", "v9", "v6"},
		{"unknown architecture variants", "riscv64", "v1", "v2", "v1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			baseJSON, err := json.Marshal(specv1.Platform{OS: "linux", Architecture: tt.arch, Variant: tt.base})
			if err != nil {
				t.Fatal(err)
			}
			base := writeTestFile(t, dir, "base.json", string(baseJSON))
			configPath := filepath.Join(dir, "config.json")
			args := []string{"--architecture", tt.arch, "--base-config", base, "--config", configPath}
			if tt.target != "" {
				args = append(args, "--variant", tt.target)
			}
			_, descriptor := buildManifest(t, dir, args...)
			raw, err := os.ReadFile(configPath)
			if err != nil {
				t.Fatal(err)
			}
			var config specv1.Platform
			if err := json.Unmarshal(raw, &config); err != nil {
				t.Fatal(err)
			}
			if got := config.Variant; got != tt.want {
				t.Errorf("config variant = %q, want %q", got, tt.want)
			}
			if descriptor.Platform == nil || descriptor.Platform.Variant != tt.want {
				t.Errorf("descriptor platform = %+v, want variant %q", descriptor.Platform, tt.want)
			}
		})
	}
}

func TestRequireVariant(t *testing.T) {
	// With no variant declared on an ARM layout, Bazel only sees the
	// target variant. The config becomes available when the action runs.
	for _, tt := range []struct {
		base, target string
		wantErr      bool
	}{
		{"", "v6", false},
		{"v5", "v6", false},
		{"v6", "v6", false},
		{"v7", "v6", true},
		{"v7", "v7", false},
		{"v7", "", false}, // The implicit ARM target also supports v7.
	} {
		t.Run(tt.base+"-as-"+tt.target, func(t *testing.T) {
			resetManifestFlags()
			t.Cleanup(resetManifestFlags)
			architecture, variant, requireVariant = "arm", tt.target, true
			config := specv1.Image{Platform: specv1.Platform{OS: "linux", Architecture: "arm", Variant: tt.base}}
			err := overlayNewConfigValues(&config, nil, nil)
			if (err != nil) != tt.wantErr {
				t.Fatalf("overlayNewConfigValues() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err == nil && config.Variant != tt.target {
				t.Errorf("config variant = %q, want advertised variant %q", config.Variant, tt.target)
			}
		})
	}
}

// resetManifestFlags clears the package-level flag variables so each test case
// starts from a clean slate (flags must not leak between cases).
func resetManifestFlags() {
	operatingSystem = "linux"
	architecture = "amd64"
	variant = ""
	requireVariant = false
	user = ""
	env = stringMap{}
	envFile = ""
	entrypoint = stringList{}
	cmd = stringList{}
	workingDir = ""
	labels = stringMap{}
	additionalImageLabelsFile = ""
	stopSignal = ""
}

func TestOverlayNewConfigValues(t *testing.T) {
	base := specv1.ImageConfig{
		User:       "baseuser",
		WorkingDir: "/base",
		StopSignal: "SIGTERM",
		Entrypoint: []string{"/base-entry"},
		Cmd:        []string{"base-arg"},
	}

	tests := []struct {
		name           string
		user           string
		workingDir     string
		stopSignal     string
		entrypoint     stringList
		cmd            stringList
		wantUser       string
		wantWorkingDir string
		wantStopSignal string
		wantEntrypoint []string
		wantCmd        []string
	}{
		{
			name:           "all inherit (sentinel defaults)",
			user:           inheritFromBase,
			workingDir:     inheritFromBase,
			stopSignal:     inheritFromBase,
			entrypoint:     stringList{inheritFromBase},
			cmd:            stringList{inheritFromBase},
			wantUser:       "baseuser",
			wantWorkingDir: "/base",
			wantStopSignal: "SIGTERM",
			wantEntrypoint: []string{"/base-entry"},
			wantCmd:        []string{"base-arg"},
		},
		{
			name:           "all unset (explicit empty)",
			user:           "",
			workingDir:     "",
			stopSignal:     "",
			entrypoint:     stringList{},
			cmd:            stringList{},
			wantUser:       "",
			wantWorkingDir: "",
			wantStopSignal: "",
			wantEntrypoint: nil,
			wantCmd:        nil,
		},
		{
			name:           "explicit values override",
			user:           "nobody",
			workingDir:     "/app",
			stopSignal:     "SIGKILL",
			entrypoint:     stringList{"/app/bin"},
			cmd:            stringList{"--serve"},
			wantUser:       "nobody",
			wantWorkingDir: "/app",
			wantStopSignal: "SIGKILL",
			wantEntrypoint: []string{"/app/bin"},
			// entrypoint was set -> inherited cmd cleared, then cmd override applies
			wantCmd: []string{"--serve"},
		},
		{
			name:           "entrypoint appends to base, cmd inherits (cleared by entrypoint set)",
			user:           inheritFromBase,
			workingDir:     inheritFromBase,
			stopSignal:     inheritFromBase,
			entrypoint:     stringList{inheritFromBase, "--verbose"},
			cmd:            stringList{inheritFromBase},
			wantUser:       "baseuser",
			wantWorkingDir: "/base",
			wantStopSignal: "SIGTERM",
			wantEntrypoint: []string{"/base-entry", "--verbose"},
			// entrypoint explicitly set clears inherited cmd; cmd sentinel is a no-op
			wantCmd: nil,
		},
		{
			name:           "cmd appends to base, entrypoint inherits",
			user:           inheritFromBase,
			workingDir:     inheritFromBase,
			stopSignal:     inheritFromBase,
			entrypoint:     stringList{inheritFromBase},
			cmd:            stringList{inheritFromBase, "extra"},
			wantUser:       "baseuser",
			wantWorkingDir: "/base",
			wantStopSignal: "SIGTERM",
			wantEntrypoint: []string{"/base-entry"}, // pure inherit -> untouched
			wantCmd:        []string{"base-arg", "extra"},
		},
		{
			name:           "entrypoint set, cmd explicitly unset",
			user:           inheritFromBase,
			workingDir:     inheritFromBase,
			stopSignal:     inheritFromBase,
			entrypoint:     stringList{"/new-entry"},
			cmd:            stringList{},
			wantUser:       "baseuser",
			wantWorkingDir: "/base",
			wantStopSignal: "SIGTERM",
			wantEntrypoint: []string{"/new-entry"},
			wantCmd:        nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetManifestFlags()
			user = tt.user
			workingDir = tt.workingDir
			stopSignal = tt.stopSignal
			entrypoint = tt.entrypoint
			cmd = tt.cmd

			cfg := specv1.Image{Config: base}
			// deep-copy the slices so the shared base fixture is not mutated
			cfg.Config.Entrypoint = append([]string(nil), base.Entrypoint...)
			cfg.Config.Cmd = append([]string(nil), base.Cmd...)

			if err := overlayNewConfigValues(&cfg, nil, nil); err != nil {
				t.Fatalf("overlayNewConfigValues: %v", err)
			}
			if cfg.Config.User != tt.wantUser {
				t.Errorf("User = %q, want %q", cfg.Config.User, tt.wantUser)
			}
			if cfg.Config.WorkingDir != tt.wantWorkingDir {
				t.Errorf("WorkingDir = %q, want %q", cfg.Config.WorkingDir, tt.wantWorkingDir)
			}
			if cfg.Config.StopSignal != tt.wantStopSignal {
				t.Errorf("StopSignal = %q, want %q", cfg.Config.StopSignal, tt.wantStopSignal)
			}
			if !reflect.DeepEqual(nilIfEmpty(cfg.Config.Entrypoint), tt.wantEntrypoint) {
				t.Errorf("Entrypoint = %v, want %v", cfg.Config.Entrypoint, tt.wantEntrypoint)
			}
			if !reflect.DeepEqual(nilIfEmpty(cfg.Config.Cmd), tt.wantCmd) {
				t.Errorf("Cmd = %v, want %v", cfg.Config.Cmd, tt.wantCmd)
			}
		})
	}
}

// TestOverlayNewConfigValuesNoBase verifies that inheriting or expanding against
// an absent base leaves the field empty rather than erroring.
func TestOverlayNewConfigValuesNoBase(t *testing.T) {
	resetManifestFlags()
	user = inheritFromBase
	workingDir = inheritFromBase
	stopSignal = inheritFromBase
	entrypoint = stringList{inheritFromBase}
	cmd = stringList{inheritFromBase, "extra"} // sentinel expands to nothing

	cfg := specv1.Image{} // no base config

	if err := overlayNewConfigValues(&cfg, nil, nil); err != nil {
		t.Fatalf("overlayNewConfigValues: %v", err)
	}
	if cfg.Config.User != "" {
		t.Errorf("User = %q, want empty", cfg.Config.User)
	}
	if len(cfg.Config.Entrypoint) != 0 {
		t.Errorf("Entrypoint = %v, want empty", cfg.Config.Entrypoint)
	}
	if !reflect.DeepEqual(cfg.Config.Cmd, []string{"extra"}) {
		t.Errorf("Cmd = %v, want [extra]", cfg.Config.Cmd)
	}
}

func nilIfEmpty(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	return s
}

// TestOverlayNewConfigValuesAdditionalLabels verifies that labels from the
// --additional-image-labels-file are merged into the config, that per-target
// --label values take precedence over file entries for matching keys, and that
// an empty file contributes nothing.
func TestOverlayNewConfigValuesAdditionalLabels(t *testing.T) {
	dir := t.TempDir()

	writeFile := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("writing %s: %v", name, err)
		}
		return path
	}

	t.Run("file only", func(t *testing.T) {
		resetManifestFlags()
		additionalImageLabelsFile = writeFile("labels.txt", "team=platform\ntier=backend\n")

		cfg := specv1.Image{}
		if err := overlayNewConfigValues(&cfg, nil, nil); err != nil {
			t.Fatalf("overlayNewConfigValues: %v", err)
		}
		want := map[string]string{"team": "platform", "tier": "backend"}
		if !reflect.DeepEqual(cfg.Config.Labels, want) {
			t.Errorf("Labels = %v, want %v", cfg.Config.Labels, want)
		}
	})

	t.Run("per-target label overrides file", func(t *testing.T) {
		resetManifestFlags()
		additionalImageLabelsFile = writeFile("labels2.txt", "team=platform\nowner=fromfile\n")
		labels = stringMap{"owner": "fromflag", "extra": "flagonly"}

		cfg := specv1.Image{}
		if err := overlayNewConfigValues(&cfg, nil, nil); err != nil {
			t.Fatalf("overlayNewConfigValues: %v", err)
		}
		want := map[string]string{
			"team":  "platform", // from file
			"owner": "fromflag", // --label wins over file
			"extra": "flagonly", // from --label
		}
		if !reflect.DeepEqual(cfg.Config.Labels, want) {
			t.Errorf("Labels = %v, want %v", cfg.Config.Labels, want)
		}
	})

	t.Run("JSON file", func(t *testing.T) {
		resetManifestFlags()
		additionalImageLabelsFile = writeFile("labels.json", `{"team":"platform","tier":"backend"}`)

		cfg := specv1.Image{}
		if err := overlayNewConfigValues(&cfg, nil, nil); err != nil {
			t.Fatalf("overlayNewConfigValues: %v", err)
		}
		want := map[string]string{"team": "platform", "tier": "backend"}
		if !reflect.DeepEqual(cfg.Config.Labels, want) {
			t.Errorf("Labels = %v, want %v", cfg.Config.Labels, want)
		}
	})

	t.Run("empty file is a no-op", func(t *testing.T) {
		resetManifestFlags()
		additionalImageLabelsFile = writeFile("empty.txt", "")

		cfg := specv1.Image{}
		if err := overlayNewConfigValues(&cfg, nil, nil); err != nil {
			t.Fatalf("overlayNewConfigValues: %v", err)
		}
		if len(cfg.Config.Labels) != 0 {
			t.Errorf("Labels = %v, want empty", cfg.Config.Labels)
		}
	})
}

func TestOverlayConfigFromFileOSVersion(t *testing.T) {
	dir := t.TempDir()
	writeFile := func(name, content string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		return p
	}

	t.Run("merges OSVersion from config fragment", func(t *testing.T) {
		frag := writeFile("frag.json", `{"os":"windows","architecture":"amd64","os.version":"10.0.20348.2031"}`)
		cfg := specv1.Image{}
		if err := overlayConfigFromFile(&cfg, frag, false); err != nil {
			t.Fatalf("overlayConfigFromFile: %v", err)
		}
		if cfg.OSVersion != "10.0.20348.2031" {
			t.Errorf("OSVersion = %q, want %q", cfg.OSVersion, "10.0.20348.2031")
		}
	})

	t.Run("preserves existing OSVersion when fragment omits it", func(t *testing.T) {
		frag := writeFile("frag_empty.json", `{"os":"windows","architecture":"amd64"}`)
		cfg := specv1.Image{
			Platform: specv1.Platform{OSVersion: "10.0.17763.1"},
		}
		if err := overlayConfigFromFile(&cfg, frag, false); err != nil {
			t.Fatalf("overlayConfigFromFile: %v", err)
		}
		if cfg.OSVersion != "10.0.17763.1" {
			t.Errorf("OSVersion = %q, want %q", cfg.OSVersion, "10.0.17763.1")
		}
	})
}

func TestOverlayConfigFromFileCreated(t *testing.T) {
	existing := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	fromFragment := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	tests := []struct {
		name     string
		fragment string
		created  *time.Time
		want     *time.Time
	}{
		{"takes created from fragment", `{"created":"2026-01-02T03:04:05Z"}`, nil, &fromFragment},
		{"fragment replaces existing created", `{"created":"2026-01-02T03:04:05Z"}`, &existing, &fromFragment},
		{"created missing everywhere", `{}`, nil, nil},
		{"keeps existing created when fragment omits it", `{}`, &existing, &existing},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			frag := filepath.Join(t.TempDir(), "frag.json")
			if err := os.WriteFile(frag, []byte(tt.fragment), 0o644); err != nil {
				t.Fatalf("write fragment: %v", err)
			}
			cfg := specv1.Image{Created: tt.created}
			if err := overlayConfigFromFile(&cfg, frag, false); err != nil {
				t.Fatalf("overlayConfigFromFile: %v", err)
			}
			if !reflect.DeepEqual(cfg.Created, tt.want) {
				t.Errorf("Created = %v, want %v", cfg.Created, tt.want)
			}
		})
	}
}
