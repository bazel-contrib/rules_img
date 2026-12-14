package zipfs

import (
	"archive/tar"
	"archive/zip"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"slices"
	"strings"
	"time"
)

// Builder collects entries by name so insertion order does not affect the
// archive. Files on disk are opened at build time. Streamed inputs share a
// single temporary file, also used to materialize hard links.
type Builder struct {
	// CreateParentDirectories adds implicit directories with mode 0755.
	CreateParentDirectories bool
	// ParentMetadata optionally applies layer metadata to implicit directories.
	ParentMetadata func(*tar.Header) error

	entries map[string]member
	spool   *os.File
}

type member struct {
	hdr       tar.Header
	file      string
	offset    int64
	inputFile bool
}

// Close releases the temporary storage, if any.
func (b *Builder) Close() error {
	if b.spool == nil {
		return nil
	}
	return errors.Join(b.spool.Close(), os.Remove(b.spool.Name()))
}

func (b *Builder) add(m member) error {
	h := m.hdr
	name, err := cleanName(strings.TrimLeft(h.Name, "/"))
	if err != nil {
		return err
	}
	if name == "." {
		if h.Typeflag == tar.TypeDir {
			return nil
		}
		return fmt.Errorf("invalid ZIP member %q", h.Name)
	}
	switch h.Typeflag {
	case tar.TypeLink:
		target, err := cleanName(strings.TrimLeft(h.Linkname, "/"))
		if err != nil {
			return err
		}
		original, ok := b.entries[target]
		if !ok || original.hdr.Typeflag != tar.TypeReg {
			return fmt.Errorf("ZIP hard link %q has no regular target %q", name, target)
		}
		m = original
	case tar.TypeSymlink:
		if h.Linkname == "" || len(h.Linkname) > 65535 || strings.ContainsRune(h.Linkname, 0) {
			return fmt.Errorf("invalid ZIP symlink %q", name)
		}
	case tar.TypeDir, tar.TypeReg:
	case tar.TypeRegA, tar.TypeCont, tar.TypeGNUSparse:
		m.hdr.Typeflag = tar.TypeReg
	default:
		return fmt.Errorf("unsupported ZIP file type %q for %q", h.Typeflag, name)
	}
	if b.entries == nil {
		b.entries = make(map[string]member)
	}
	if b.CreateParentDirectories {
		for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
			if _, ok := b.entries[dir]; ok {
				break
			}
			parent := tar.Header{Name: dir, Typeflag: tar.TypeDir, Mode: 0o755}
			if b.ParentMetadata != nil {
				if err := b.ParentMetadata(&parent); err != nil {
					return err
				}
			}
			b.entries[dir] = member{hdr: parent}
		}
	}
	b.entries[name] = m
	return nil
}

func (b *Builder) WriteHeader(h *tar.Header) error {
	if h.Typeflag == tar.TypeXGlobalHeader {
		return nil
	}
	if h.Size != 0 && h.FileInfo().Mode().IsRegular() && h.Typeflag != tar.TypeLink {
		return fmt.Errorf("missing ZIP content for %q", h.Name)
	}
	return b.add(member{hdr: *h})
}

func (b *Builder) WriteRegular(h *tar.Header, r io.Reader) error {
	return b.writeRegular(h, r, false)
}

// WriteTreeFile records a file from a tree artifact. Unlike embedded base
// metadata or an archive member, it has its own blob in the input CAS.
func (b *Builder) WriteTreeFile(h *tar.Header, r io.Reader) error {
	return b.writeRegular(h, r, true)
}

func (b *Builder) writeRegular(h *tar.Header, r io.Reader, inputFile bool) error {
	if h.Size == 0 {
		return b.WriteHeader(h)
	}
	if b.spool == nil {
		f, err := os.CreateTemp("", "zip-layer-*")
		if err != nil {
			return err
		}
		b.spool = f
	}
	offset, err := b.spool.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	if _, err := io.CopyN(b.spool, r, h.Size); err != nil {
		return fmt.Errorf("reading %q: %w", h.Name, err)
	}
	return b.add(member{hdr: *h, offset: offset, inputFile: inputFile})
}

func (b *Builder) WriteRegularFromPath(h *tar.Header, file string) error {
	return b.add(member{hdr: *h, file: file, inputFile: true})
}

// ZIP has no hard links, so each path gets its own copy.
func (b *Builder) WriteRegularDeduplicated(h *tar.Header, r io.Reader) error {
	return b.WriteRegular(h, r)
}

func (b *Builder) WriteRegularDeduplicatedKnownHash(h *tar.Header, r io.Reader, _ []byte) error {
	return b.WriteRegular(h, r)
}

func (b *Builder) WriteRegularFromPathDeduplicated(h *tar.Header, file string) error {
	return b.WriteRegularFromPath(h, file)
}

func header(name string, h *tar.Header, store bool) (*zip.FileHeader, error) {
	if uint64(h.Uid) > math.MaxUint32 || uint64(h.Gid) > math.MaxUint32 {
		return nil, fmt.Errorf("ZIP ownership out of range for %q", name)
	}
	z := &zip.FileHeader{Name: name}
	z.SetMode(h.FileInfo().Mode())
	if h.Typeflag == tar.TypeDir {
		z.Name += "/"
	} else if h.Typeflag == tar.TypeReg && !store {
		z.Method = zip.Deflate
	}
	// Version 1, with two four-byte IDs (11 bytes including the lengths).
	z.Extra = binary.LittleEndian.AppendUint16(nil, unixID)
	z.Extra = append(z.Extra, 11, 0, 1, 4)
	z.Extra = binary.LittleEndian.AppendUint32(z.Extra, uint32(h.Uid))
	z.Extra = append(z.Extra, 4)
	z.Extra = binary.LittleEndian.AppendUint32(z.Extra, uint32(h.Gid))
	// The extended timestamp represents Unix seconds. DOS dates start in
	// 1980, so set the fallback separately for the common epoch timestamp.
	sec := max(int64(0), min(h.ModTime.Unix(), int64(math.MaxUint32)))
	t := time.Unix(sec, 0).UTC()
	if t.Year() < 1980 {
		z.ModifiedDate = 1<<5 | 1
		z.Extra = append(z.Extra, 0x55, 0x54, 5, 0, 1)
		z.Extra = binary.LittleEndian.AppendUint32(z.Extra, uint32(sec))
	} else {
		z.Modified = t
	}
	return z, nil
}

func (b *Builder) writeContent(w io.Writer, m member) error {
	if m.hdr.Typeflag == tar.TypeSymlink {
		_, err := io.WriteString(w, m.hdr.Linkname)
		return err
	}
	if m.hdr.Typeflag != tar.TypeReg || m.hdr.Size == 0 {
		return nil
	}
	var r io.Reader
	if m.file != "" {
		f, err := os.Open(m.file)
		if err != nil {
			return err
		}
		defer f.Close()
		r = f
	} else {
		if b.spool == nil {
			return fmt.Errorf("missing ZIP content for %q", m.hdr.Name)
		}
		r = io.NewSectionReader(b.spool, m.offset, m.hdr.Size)
	}
	_, err := io.CopyN(w, r, m.hdr.Size)
	return err
}

// Build writes a ZIP in name order. If digests is non-nil, it records the
// hashes of stored files that can be referenced in a compact stream.
func (b *Builder) Build(out io.Writer, store bool, digests map[string][]byte) error {
	var names []string
	for name := range b.entries {
		names = append(names, name)
	}
	slices.Sort(names)
	zw := zip.NewWriter(out)
	for _, name := range names {
		m := b.entries[name]
		// Descendants sort together, but siblings like "a.b" can sort
		// between "a" and "a/b". Search for the first possible descendant.
		if m.hdr.Typeflag != tar.TypeDir {
			prefix := name + "/"
			if i, _ := slices.BinarySearch(names, prefix); i < len(names) && strings.HasPrefix(names[i], prefix) {
				return fmt.Errorf("ZIP member %q below non-directory %q", names[i], name)
			}
		}
		h, err := header(name, &m.hdr, store)
		if err != nil {
			return err
		}
		w, err := zw.CreateHeader(h)
		if err != nil {
			return err
		}
		record := digests != nil && store && m.inputFile && m.hdr.Size > 0
		if record {
			hash := sha256.New()
			if err := b.writeContent(io.MultiWriter(w, hash), m); err != nil {
				return err
			}
			digests[name] = hash.Sum(nil)
		} else if err := b.writeContent(w, m); err != nil {
			return fmt.Errorf("writing %q: %w", name, err)
		}
	}
	return zw.Close()
}
