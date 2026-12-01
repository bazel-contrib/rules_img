package mtree

import (
	"archive/tar"
	"bytes"
	"testing"
)

// TestParseEntriesDecodesLink checks that ParseEntries exposes the vis-decoded
// symlink target in Link while leaving the raw keyword untouched.
func TestParseEntriesDecodesLink(t *testing.T) {
	var tarBuf bytes.Buffer
	tw := tar.NewWriter(&tarBuf)
	writeHeader(t, tw, &tar.Header{Typeflag: tar.TypeSymlink, Name: "bin", Linkname: "usr/bin"}, "")
	writeHeader(t, tw, &tar.Header{Typeflag: tar.TypeSymlink, Name: "spaced", Linkname: "/opt/my app"}, "")
	writeHeader(t, tw, &tar.Header{Typeflag: tar.TypeReg, Name: "file", Mode: 0o644}, "")
	if err := tw.Close(); err != nil {
		t.Fatalf("tar Close: %v", err)
	}
	var spec bytes.Buffer
	if err := Write(&tarBuf, &spec, Options{Keywords: []string{"type", "mode", "link"}}, nil); err != nil {
		t.Fatalf("Write: %v", err)
	}
	entries, err := ParseEntries(&spec)
	if err != nil {
		t.Fatalf("ParseEntries: %v", err)
	}
	got := map[string]ParsedEntry{}
	for _, e := range entries {
		got[e.Path] = e
	}
	if l := got["bin"].Link; l != "usr/bin" {
		t.Errorf("bin Link = %q, want %q", l, "usr/bin")
	}
	if l := got["spaced"].Link; l != "/opt/my app" {
		t.Errorf("spaced Link = %q, want %q", l, "/opt/my app")
	}
	if raw := got["spaced"].Keywords["link"]; raw == "/opt/my app" {
		t.Errorf("spaced link keyword %q should stay vis-encoded", raw)
	}
	if l := got["file"].Link; l != "" {
		t.Errorf("file Link = %q, want empty", l)
	}
}
