package zipfs

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"
	"time"
)

func fixture(t *testing.T, names ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for i, name := range names {
		h := &zip.FileHeader{Name: name, Method: zip.Store}
		if i == 1 {
			h.Method = zip.Deflate
			// Info-ZIP version 1 with a two-byte UID and a one-byte GID.
			h.Extra = []byte{0x75, 0x78, 6, 0, 1, 2, 0xe8, 3, 1, 42}
		}
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if name != "empty" {
			if _, err := io.WriteString(w, "contents"); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestMixedInput(t *testing.T) {
	data := fixture(t, "app", "dir/config", "empty")
	entries := map[string]*tar.Header{}
	err := Walk(bytes.NewReader(data), func(h *tar.Header, f *zip.File) error {
		entries[h.Name] = h
		return Read(f, func(r io.Reader) error {
			body, err := io.ReadAll(r)
			if err != nil {
				return err
			}
			want := "contents"
			if h.Name == "empty" {
				want = ""
			}
			if string(body) != want {
				t.Errorf("%s has payload %q", h.Name, body)
			}
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 || entries["app"].Uid != 0 || entries["app"].Gid != 0 || entries["dir/config"].Uid != 1000 || entries["dir/config"].Gid != 42 || entries["empty"].Size != 0 {
		t.Fatalf("wrong ZIP entries: %+v", entries)
	}
}

func TestInvalidArchive(t *testing.T) {
	read := func(data []byte) error {
		return Walk(bytes.NewReader(data), func(_ *tar.Header, f *zip.File) error {
			if f == nil {
				return nil
			}
			return Read(f, func(io.Reader) error { return nil })
		})
	}
	for _, names := range [][]string{{"/app"}, {"C:/app"}, {"a/../app"}, {"../app"}, {"a\\b"}, {"a\x00b"}, {"a", "./a"}, {"a", "a/b"}, {"a/b", "a"}} {
		if err := read(fixture(t, names...)); err == nil {
			t.Errorf("accepted %q", names)
		}
	}
	for _, tc := range []struct {
		name   string
		offset int
		value  uint16
	}{{"encrypted", 8, 1}, {"method", 10, 99}} {
		data := fixture(t, "app")
		pos := bytes.Index(data, []byte("PK\x01\x02"))
		binary.LittleEndian.PutUint16(data[pos+tc.offset:], tc.value)
		if err := read(data); err == nil {
			t.Errorf("accepted invalid %s", tc.name)
		}
	}
	data := fixture(t, "app")
	data[bytes.Index(data, []byte("contents"))] ^= 1
	if err := read(data); !errors.Is(err, zip.ErrChecksum) {
		t.Fatalf("corrupt member: %v", err)
	}
	// A zero CRC in the directory must not bypass verification.
	data = fixture(t, "app")
	pos := bytes.Index(data, []byte("PK\x01\x02"))
	clear(data[pos+8 : pos+10])
	clear(data[pos+16 : pos+20])
	if err := read(data); !errors.Is(err, zip.ErrChecksum) {
		t.Fatalf("zero CRC: %v", err)
	}
	if err := read(data[:len(data)-10]); err == nil {
		t.Fatal("accepted truncated archive")
	}
}

func TestHardLinksAndTimestamps(t *testing.T) {
	var b Builder
	defer b.Close()
	h := &tar.Header{Name: "/source", Typeflag: tar.TypeReg, Size: 3, Mode: 0750, Uid: 1, Gid: 2, ModTime: time.Unix(1672531201, 0)}
	if err := b.WriteRegular(h, bytes.NewBufferString("abc")); err != nil {
		t.Fatal(err)
	}
	if err := b.WriteHeader(&tar.Header{Name: "copy", Typeflag: tar.TypeLink, Linkname: "source"}); err != nil {
		t.Fatal(err)
	}
	if err := b.WriteHeader(&tar.Header{Name: "dev", Typeflag: tar.TypeChar}); err == nil {
		t.Fatal("accepted device node")
	}
	var buf bytes.Buffer
	if err := b.Build(&buf, false, nil); err != nil {
		t.Fatal(err)
	}
	count := 0
	if err := Walk(bytes.NewReader(buf.Bytes()), func(got *tar.Header, f *zip.File) error {
		count++
		if got.Typeflag != tar.TypeReg || got.Mode != h.Mode || got.Uid != 1 || got.Gid != 2 || !got.ModTime.Equal(h.ModTime) {
			t.Fatalf("wrong metadata: %+v", got)
		}
		return Read(f, func(r io.Reader) error {
			data, err := io.ReadAll(r)
			if string(data) != "abc" {
				t.Errorf("%s contains %q", got.Name, data)
			}
			return err
		})
	}); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("got %d entries", count)
	}
}

func TestBuilderAncestors(t *testing.T) {
	for _, flag := range []byte{tar.TypeReg, tar.TypeSymlink} {
		var b Builder
		for _, name := range []string{"a/b/c", "a.b"} {
			if err := b.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg}); err != nil {
				t.Fatal(err)
			}
		}
		if err := b.Build(io.Discard, true, nil); err != nil {
			t.Fatalf("implicit directories: %v", err)
		}
		if err := b.WriteHeader(&tar.Header{Name: "a", Typeflag: flag, Linkname: "target"}); err != nil {
			t.Fatal(err)
		}
		if err := b.Build(io.Discard, true, nil); err == nil {
			t.Errorf("accepted child below type %q", flag)
		}
	}
}
