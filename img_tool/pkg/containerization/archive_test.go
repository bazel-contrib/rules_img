package containerization

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"testing"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

func readTar(t *testing.T, data []byte) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	tr := tar.NewReader(bytes.NewReader(data))
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return files
		}
		if err != nil {
			t.Fatal(err)
		}
		if _, dup := files[hdr.Name]; dup {
			t.Fatalf("archive has %s twice", hdr.Name)
		}
		if hdr.Typeflag != tar.TypeReg {
			t.Errorf("%s is not a regular file", hdr.Name)
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		files[hdr.Name] = b
	}
}

func TestWriteReferenceArchive(t *testing.T) {
	var buf bytes.Buffer
	desc := ocispec.Descriptor{
		MediaType:   ocispec.MediaTypeImageIndex,
		Digest:      "sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
		Size:        0,
		Annotations: map[string]string{"keep": "me"},
	}
	if err := WriteReferenceArchive(&buf, []Reference{
		{Name: "example.com/a:1", Descriptor: desc},
		{Name: "example.com/a:2", Descriptor: desc},
	}); err != nil {
		t.Fatal(err)
	}
	files := readTar(t, buf.Bytes())
	if len(files) != 2 {
		t.Errorf("archive holds %d members, want only %s and %s", len(files), ocispec.ImageLayoutFile, ocispec.ImageIndexFile)
	}
	if got := string(files[ocispec.ImageLayoutFile]); got != `{"imageLayoutVersion":"1.0.0"}` {
		t.Errorf("oci-layout = %s", got)
	}
	var index ocispec.Index
	if err := json.Unmarshal(files[ocispec.ImageIndexFile], &index); err != nil {
		t.Fatal(err)
	}
	if len(index.Manifests) != 2 {
		t.Fatalf("index has %d entries, want 2", len(index.Manifests))
	}
	for i, name := range []string{"example.com/a:1", "example.com/a:2"} {
		got := index.Manifests[i]
		if got.Digest != desc.Digest || got.Annotations[AnnotationImageName] != name ||
			got.Annotations[AnnotationContainerdImageName] != name || got.Annotations["keep"] != "me" {
			t.Errorf("entry %d = %+v", i, got)
		}
	}
	if _, ok := desc.Annotations[AnnotationImageName]; ok {
		t.Error("WriteReferenceArchive mutated the caller's annotations")
	}
}

func TestDecodeError(t *testing.T) {
	err := decodeError("contentGet", []byte(`{"code":"notFound","message":"digest sha256:abc not found"}`))
	var e *Error
	if !errors.As(err, &e) || e.Code != "notFound" || e.Route != "contentGet" {
		t.Fatalf("decodeError() = %#v", err)
	}
	if !IsNotFound(err) {
		t.Error("IsNotFound() = false for a notFound error")
	}
	if IsNotFound(decodeError("imageLoad", []byte(`{"code":"invalidArgument","message":"bad"}`))) {
		t.Error("IsNotFound() = true for invalidArgument")
	}
	if err := decodeError("imageLoad", []byte(`not json`)); err == nil || IsNotFound(err) {
		t.Errorf("decodeError(malformed) = %v", err)
	}
}

func TestWriteReferenceArchiveWithoutName(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteReferenceArchive(&buf, []Reference{{Descriptor: ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageManifest,
		Digest:    "sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
	}}}); err != nil {
		t.Fatal(err)
	}
	var index ocispec.Index
	if err := json.Unmarshal(readTar(t, buf.Bytes())[ocispec.ImageIndexFile], &index); err != nil {
		t.Fatal(err)
	}
	// Without annotations the daemon names the image "untagged@<digest>".
	if len(index.Manifests) != 1 || len(index.Manifests[0].Annotations) != 0 {
		t.Errorf("index = %+v, want one entry without annotations", index)
	}
}
