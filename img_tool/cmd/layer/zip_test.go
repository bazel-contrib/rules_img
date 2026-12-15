package layer

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/bazel-contrib/rules_img/img_tool/pkg/api"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/basemeta"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/compactstream"
)

func TestZipLayer(t *testing.T) {
	app := bytes.Repeat([]byte("executable"), 5000)
	sum := sha256.Sum256(app)
	for _, tc := range []struct {
		name       string
		method     uint16
		refs       int
		annotation string
	}{
		{"default", zip.Deflate, 0, "DERIVE_FROM_DIFF_ID"},
		{"store", zip.Store, 1, "explicit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			file := filepath.Join(dir, "app")
			if err := os.WriteFile(file, app, 0o644); err != nil {
				t.Fatal(err)
			}
			read := func(name string) []byte {
				t.Helper()
				b, err := os.ReadFile(name)
				if err != nil {
					t.Fatal(err)
				}
				return b
			}
			out := filepath.Join(dir, "layer.zip")
			const key = "io.deis.oras.content.digest"
			args := []string{
				"--annotation", key + "=" + tc.annotation,
				"--layer-format", "zip", "--format", "gzip", "--estargz",
				"--create-parent-directories", "--add", "/bin/app=" + file,
				"--symlink", "/link=bin/app",
				"--default-metadata", `{"uid":1000,"gid":1001,"mode":"0755","mtime":"2023-01-01T00:00:00Z"}`,
				"--file-metadata", `bin={"mode":"0700"}`,
			}
			if tc.method == zip.Store {
				args = append(args, "--zip-compression", "store")
			}
			LayerProcess(t.Context(), append(args, "--metadata", out+".json", "--compact-stream", out+".cs", "--compact-stream-inline-threshold", "4096", out))
			data := read(out)
			var metadata api.Descriptor
			if err := json.Unmarshal(read(out+".json"), &metadata); err != nil {
				t.Fatal(err)
			}
			digest := fmt.Sprintf("sha256:%x", sha256.Sum256(data))
			if metadata.MediaType != "application/zip" || metadata.Size != int64(len(data)) || metadata.Digest != digest || metadata.DiffID != digest {
				t.Fatalf("wrong ZIP descriptor: %+v", metadata)
			}
			want := tc.annotation
			if want == "DERIVE_FROM_DIFF_ID" {
				want = digest
			}
			if metadata.Annotations[key] != want {
				t.Errorf("ORAS digest = %q, want %q", metadata.Annotations[key], want)
			}
			zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
			if err != nil {
				t.Fatal(err)
			}
			if len(zr.File) != 3 || zr.File[0].Name != "bin/" || zr.File[1].Name != "bin/app" || zr.File[1].Method != tc.method || zr.File[2].Mode()&os.ModeSymlink == 0 {
				t.Fatalf("unexpected ZIP members: %v", zr.File)
			}
			stream := read(out + ".cs")
			info, err := compactstream.Inspect(bytes.NewReader(stream))
			if err != nil {
				t.Fatal(err)
			}
			if info.Header.ContentFormat != compactstream.ContentFormatZip || len(info.Refs) != tc.refs {
				t.Fatalf("unexpected compact ZIP: %+v", info)
			}
			var rebuilt bytes.Buffer
			if err := compactstream.Reconstruct(t.Context(), bytes.NewReader(stream), blobStore{string(sum[:]): app}, &rebuilt); err != nil {
				t.Fatal(err)
			}
			LayerProcess(t.Context(), append(args, out+".again"))
			if !bytes.Equal(data, rebuilt.Bytes()) || !bytes.Equal(data, read(out+".again")) {
				t.Fatal("ZIP output differs between builds")
			}

			LayerProcess(t.Context(), []string{"--import-zip", out, "--format", "none", out + ".tar"})
			tr := tar.NewReader(bytes.NewReader(read(out + ".tar")))
			seen := map[string]bool{}
			for {
				h, err := tr.Next()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				seen[h.Name] = true
				switch h.Name {
				case "bin/":
					if h.Mode != 0o700 || h.ModTime.Unix() != 1672531200 {
						t.Errorf("generated directory: %+v", h)
					}
				case "bin/app":
					payload, err := io.ReadAll(tr)
					if err != nil || !bytes.Equal(payload, app) || h.Mode != 0o755 || h.Uid != 1000 || h.Gid != 1001 || h.ModTime.Unix() != 1672531200 {
						t.Errorf("imported executable: %+v, %v", h, err)
					}
				case "link":
					if h.Typeflag != tar.TypeSymlink || h.Linkname != "bin/app" {
						t.Errorf("imported link: %+v", h)
					}
				}
			}
			if !seen["bin/app"] || !seen["link"] || !seen["bin/"] {
				t.Errorf("missing imported entries: %v", seen)
			}
		})
	}
}

func TestZipCompactBaseMetadata(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "base")
	w, closer, err := basemeta.Create(base)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Write(basemeta.File("etc/passwd", 0o644, []byte("app:x:1000:1000::/:/bin/sh\n"))); err != nil {
		t.Fatal(err)
	}
	if err := closer.Close(); err != nil {
		t.Fatal(err)
	}
	// Both the standalone input and files in a tree have their own CAS blobs.
	app := []byte("app")
	file := filepath.Join(dir, "app")
	if err := os.WriteFile(file, app, 0o644); err != nil {
		t.Fatal(err)
	}
	tree := filepath.Join(dir, "tree")
	if err := os.Mkdir(tree, 0o755); err != nil {
		t.Fatal(err)
	}
	dataFile := []byte("data")
	if err := os.WriteFile(filepath.Join(tree, "data"), dataFile, 0o644); err != nil {
		t.Fatal(err)
	}
	// A ZIP reader also implements fs.File, but its members are not inputs.
	archive := filepath.Join(dir, "input.zip")
	LayerProcess(t.Context(), []string{"--layer-format", "zip", "--add", "/embedded=" + base, archive})
	out := filepath.Join(dir, "layer.zip")
	LayerProcess(t.Context(), []string{
		"--layer-format", "zip", "--zip-compression", "store", "--base-metadata", base, "--import-zip", archive,
		"--add", "/app=" + file, "--add", "/tree=" + tree,
		"--compact-stream", out + ".cs", "--compact-stream-inline-threshold", "0", out,
	})
	stream, err := os.ReadFile(out + ".cs")
	if err != nil {
		t.Fatal(err)
	}
	info, err := compactstream.Inspect(bytes.NewReader(stream))
	if err != nil {
		t.Fatal(err)
	}
	if len(info.Refs) != 2 {
		t.Fatalf("got %d references, want two for app and tree/data", len(info.Refs))
	}
	appSum, dataSum := sha256.Sum256(app), sha256.Sum256(dataFile)
	blobs := blobStore{string(appSum[:]): app, string(dataSum[:]): dataFile}
	var rebuilt bytes.Buffer
	if err := compactstream.Reconstruct(t.Context(), bytes.NewReader(stream), blobs, &rebuilt); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, rebuilt.Bytes()) || !bytes.Contains(data, []byte("app:x:1000:")) {
		t.Fatal("reconstructed ZIP differs or lacks the embedded passwd file")
	}
}
