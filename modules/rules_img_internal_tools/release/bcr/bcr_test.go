package main

import (
	"archive/tar"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExtractSourceArchiveHardlink(t *testing.T) {
	const contents = "fixture contents"
	for _, tc := range []struct {
		name, prefix, link string
		valid              bool
	}{
		{"plain", "", "pkg/data", true},
		{"strip prefix", "pkg", "pkg/data", true},
		{"missing", "pkg", "pkg/missing", false},
		{"outside prefix", "pkg", "pkg-other/data", false},
		{"traversal", "pkg", "../data", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			src := filepath.Join(dir, "source.tar")
			f, err := os.Create(src)
			if err != nil {
				t.Fatal(err)
			}
			w := tar.NewWriter(f)
			for _, hdr := range []tar.Header{
				{Name: "pkg/", Typeflag: tar.TypeDir, Mode: 0755},
				{Name: "pkg/data", Typeflag: tar.TypeReg, Size: int64(len(contents))},
				{Name: "pkg-other/", Typeflag: tar.TypeDir, Mode: 0755},
				{Name: "pkg-other/data", Typeflag: tar.TypeReg, Size: int64(len(contents))},
				{Name: "pkg/copy", Typeflag: tar.TypeLink, Linkname: tc.link},
			} {
				if err := w.WriteHeader(&hdr); err != nil {
					t.Fatal(err)
				}
				if hdr.Typeflag == tar.TypeReg {
					if _, err := w.Write([]byte(contents)); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			dst := filepath.Join(dir, "dst")
			err = extractSourceArchive(src, dst, tc.prefix)
			if !tc.valid {
				if err == nil || !strings.Contains(err.Error(), "invalid hardlink") {
					t.Fatalf("expected invalid hardlink error, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(filepath.Join(dst, strings.TrimPrefix("pkg/copy", tc.prefix+"/")))
			if err != nil || string(got) != contents {
				t.Fatalf("reading extracted hardlink: got %q, %v", got, err)
			}
		})
	}
}
