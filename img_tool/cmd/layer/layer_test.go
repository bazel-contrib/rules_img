package layer

import (
	"archive/tar"
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/bazel-contrib/rules_img/img_tool/pkg/api"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/compress"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/contentmanifest"
)

func TestTreeMetadata(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"a", "b", "c"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("same content"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, handling := range []string{"full", "deduplicate_symlink"} {
		t.Run(handling, func(t *testing.T) {
			metadata, err := ParseLayerMetadata(
				`{"mode":"0644","uid":42,"gid":43,"mtime":"2023-01-01T08:00:00Z"}`,
				map[string]string{
					"app/first/b":  `{"mode":"0600"}`,
					"app/second/a": `{"mode":"0700"}`,
					"links":        `{"mode":"0750","uid":44}`,
					"links/alias":  `{"mode":"0777"}`,
				},
			)
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			_, err = handleLayerState(api.TarFormat, erofsSettings{}, api.Uncompressed, compress.TarFormatPlain, addFiles{
				{PathInImage: "app/first", File: dir, FileType: api.Directory},
				{PathInImage: "app/second", File: dir, FileType: api.Directory},
			}, nil, nil, symlinks{{LinkName: "links/alias", Target: "../app/first/a"}}, nil, baseEntries{},
				contentmanifest.NewMultiImporter(nil, api.SHA256), contentmanifest.NopExporter(), &out, metadata,
				"1", -1, 0, true, handling, false, "", 0)
			if err != nil {
				t.Fatal(err)
			}
			headers := map[string]*tar.Header{}
			reader := tar.NewReader(&out)
			for {
				header, err := reader.Next()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				headers[strings.TrimSuffix(header.Name, "/")] = header
			}
			if len(headers) != 11 {
				t.Fatalf("got %d headers, want 11: %v", len(headers), headers)
			}
			for name, want := range map[string]struct {
				mode     int64
				uid, gid int
			}{
				"app":          {0o755, 0, 0},
				"app/first":    {0o755, 0, 0},
				"app/second":   {0o755, 0, 0},
				"app/first/a":  {0o644, 42, 43},
				"app/first/b":  {0o600, 42, 43},
				"app/first/c":  {0o644, 42, 43},
				"app/second/a": {0o700, 42, 43},
				"app/second/b": {0o644, 42, 43},
				"app/second/c": {0o644, 42, 43},
				"links":        {0o750, 44, 0},
				"links/alias":  {0o777, 42, 43},
			} {
				h := headers[name]
				if h == nil {
					t.Fatalf("missing %s", name)
				}
				if h.Mode != want.mode || h.Uid != want.uid || h.Gid != want.gid || !h.ModTime.Equal(time.Date(2023, 1, 1, 8, 0, 0, 0, time.UTC)) {
					t.Errorf("%s: mode=%o uid=%d gid=%d mtime=%s", name, h.Mode, h.Uid, h.Gid, h.ModTime)
				}
			}
			for _, name := range []string{"app/first/a", "app/first/b", "app/second/a"} {
				if headers[name].Typeflag != tar.TypeReg {
					t.Errorf("%s: differently permissioned files must not be hardlinked", name)
				}
			}
			if h := headers["app/first/c"]; h.Typeflag != tar.TypeLink || h.Linkname != "app/first/a" {
				t.Errorf("identical content and metadata were not deduplicated: %+v", h)
			}
			if h := headers["links/alias"]; h.Typeflag != tar.TypeSymlink || h.Linkname != "../app/first/a" {
				t.Errorf("symlink changed: %+v", h)
			}
		})
	}
}

func TestLayerPAXRecordsBase64(t *testing.T) {
	const name = "bin/payload"
	const capability = "SCHILY.xattr.security.capability"
	const note = "SCHILY.xattr.user.note"
	const want = "\x01\x00\x00\x02\x80\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00"
	encoded := base64.StdEncoding.EncodeToString([]byte(want))

	for _, tc := range []struct {
		name string
		args []string
	}{
		{
			name: "default metadata",
			args: []string{"--default-metadata", fmt.Sprintf(
				`{"pax_records":{%q:"kept"},"pax_records_base64":{%q:%q}}`, note, capability, encoded)},
		},
		{
			name: "file metadata overrides default",
			args: []string{
				"--default-metadata", fmt.Sprintf(`{"pax_records":{%q:"kept",%q:"overridden"}}`, note, capability),
				"--file-metadata", fmt.Sprintf(`%s={"pax_records_base64":{%q:%q}}`, name, capability, encoded),
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			payload := filepath.Join(dir, "payload")
			if err := os.WriteFile(payload, []byte("payload"), 0o644); err != nil {
				t.Fatal(err)
			}
			output := filepath.Join(dir, "layer.tar")
			args := append([]string{"--format", "none", "--add", name + "=" + payload}, tc.args...)
			LayerProcess(t.Context(), append(args, output))

			data, err := os.ReadFile(output)
			if err != nil {
				t.Fatal(err)
			}
			reader := tar.NewReader(bytes.NewReader(data))
			for {
				header, err := reader.Next()
				if err != nil {
					t.Fatalf("reading layer for %s: %v", name, err)
				}
				if header.Name != name {
					continue
				}
				if got := header.PAXRecords[capability]; got != want {
					t.Errorf("binary PAX record = % x, want % x", got, want)
				}
				if got := header.PAXRecords[note]; got != "kept" {
					t.Errorf("text PAX record = %q, want %q", got, "kept")
				}
				break
			}
		})
	}
}

func TestParseLayerPAXRecordsBase64Errors(t *testing.T) {
	const key = "SCHILY.xattr.user.example"
	for _, tc := range []struct {
		name string
		json string
		want string
	}{
		{"malformed", fmt.Sprintf(`{"pax_records_base64":{%q:"!!!"}}`, key), "invalid base64"},
		{"null", fmt.Sprintf(`{"pax_records_base64":{%q:null}}`, key), "must be a base64 string"},
		{"duplicate key", fmt.Sprintf(`{"pax_records":{%q:"text"},"pax_records_base64":{%q:"AA=="}}`, key, key), "specified in both"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, input := range []struct {
				defaults  string
				overrides map[string]string
				location  string
			}{
				{tc.json, nil, "default metadata"},
				{"", map[string]string{"bin/payload": tc.json}, "bin/payload"},
			} {
				_, err := ParseLayerMetadata(input.defaults, input.overrides)
				if err == nil || !strings.Contains(err.Error(), input.location) ||
					!strings.Contains(err.Error(), key) || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("ParseLayerMetadata for %s = %v, want an error for %s containing %q", input.location, err, key, tc.want)
				}
			}
		})
	}
}

func TestRecordedCompressorJobs(t *testing.T) {
	tests := []struct {
		flag string
		want uint8
	}{
		{"1", 1},
		{"0", 1},
		{"", 1},
		{"garbage", 1},
		{"2", 2},
		{"4", 4},
		{"16", 16},
		{"17", maxRecordedCompressorJobs},     // clamped
		{"255", maxRecordedCompressorJobs},    // clamped
		{"256", maxRecordedCompressorJobs},    // clamped, must not truncate to 0
		{"257", maxRecordedCompressorJobs},    // clamped, must not truncate to 1
		{"100000", maxRecordedCompressorJobs}, // clamped
	}
	for _, tc := range tests {
		if got := recordedCompressorJobs(tc.flag); got != tc.want {
			t.Errorf("recordedCompressorJobs(%q) = %d, want %d", tc.flag, got, tc.want)
		}
	}
}

// TestRecordedCompressorJobsMatchesFactoryDecision verifies the recorded value
// selects the same gzip implementation (pgzip when >1, stdlib otherwise) as the
// compressor the build used. "nproc" and negative values both resolve to NumCPU
// in the compress factory, so the recorded value must be >1 exactly when
// NumCPU > 1 — otherwise reconstruction would pick the other implementation and
// fail the compressed-stream digest check.
func TestRecordedCompressorJobsMatchesFactoryDecision(t *testing.T) {
	n := runtime.NumCPU()
	wantParallel := n > 1
	for _, flag := range []string{"nproc", "-1", "-8"} {
		rec := recordedCompressorJobs(flag)
		if (rec > 1) != wantParallel {
			t.Errorf("recordedCompressorJobs(%q)=%d: parallel=%v, want parallel=%v (NumCPU=%d)",
				flag, rec, rec > 1, wantParallel, n)
		}
	}
}

func TestResolveCompressorJobs(t *testing.T) {
	if got := resolveCompressorJobs("8"); got != 8 {
		t.Errorf("resolveCompressorJobs(\"8\") = %d, want 8", got)
	}
	if got := resolveCompressorJobs("nproc"); got != runtime.NumCPU() {
		t.Errorf("resolveCompressorJobs(\"nproc\") = %d, want %d", got, runtime.NumCPU())
	}
	if got := resolveCompressorJobs("-1"); got != runtime.NumCPU() {
		t.Errorf("resolveCompressorJobs(\"-1\") = %d, want %d (NumCPU)", got, runtime.NumCPU())
	}
	if got := resolveCompressorJobs("bogus"); got != 0 {
		t.Errorf("resolveCompressorJobs(\"bogus\") = %d, want 0", got)
	}
}

func TestCompactStreamCompressionLevel(t *testing.T) {
	// In range: returned verbatim.
	for _, lvl := range []int{-1, 0, 6, 9, 127, -128} {
		got, err := compactStreamCompressionLevel(lvl)
		if err != nil {
			t.Errorf("compactStreamCompressionLevel(%d) unexpected error: %v", lvl, err)
		}
		if int(got) != lvl {
			t.Errorf("compactStreamCompressionLevel(%d) = %d, want %d", lvl, got, lvl)
		}
	}
	// Out of int8 range: hard-fail (must not silently truncate).
	for _, lvl := range []int{128, 129, -129, 1000} {
		if _, err := compactStreamCompressionLevel(lvl); err == nil {
			t.Errorf("compactStreamCompressionLevel(%d): expected error, got nil", lvl)
		}
	}
}

// TestHandleLayerStateEndOfArchive checks that --tar-end-of-archive terminates
// the layer with the two zero blocks POSIX requires, and that the layer stays
// byte-identical to the default one up to that point.
func TestHandleLayerStateEndOfArchive(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	build := func(endOfArchive bool) []byte {
		var out bytes.Buffer
		_, err := handleLayerState(api.TarFormat, erofsSettings{}, api.Uncompressed, compress.TarFormatPlain, addFiles{
			{PathInImage: "app/a", File: filepath.Join(dir, "a"), FileType: api.RegularFile},
		}, nil, nil, nil, nil, baseEntries{},
			contentmanifest.NewMultiImporter(nil, api.SHA256), contentmanifest.NopExporter(), &out, nil,
			"1", -1, 0, false, "full", endOfArchive, "", 0)
		if err != nil {
			t.Fatal(err)
		}
		return out.Bytes()
	}
	without, with := build(false), build(true)
	if len(with) != len(without)+1024 {
		t.Fatalf("layer with end-of-archive is %d bytes, want %d + 1024", len(with), len(without))
	}
	if !bytes.Equal(with[:len(without)], without) {
		t.Fatal("end-of-archive changed the layer before the end-of-archive blocks")
	}
	if !bytes.Equal(with[len(without):], make([]byte, 1024)) {
		t.Fatal("end-of-archive blocks are not zero")
	}
}
