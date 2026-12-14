// Package zipfs translates between ZIP members and layer entries.
package zipfs

import (
	"archive/tar"
	"archive/zip"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"hash/crc32"
	"io"
	"io/fs"
	"math"
	"path"
	"strings"
)

// Info-ZIP "new Unix" extra field, version 1. Each ID is a length byte
// followed by an unsigned little-endian value.
const unixID = 0x7875

func ownership(extra []byte) (int, int, error) {
	for len(extra) >= 4 {
		tag, n := binary.LittleEndian.Uint16(extra), int(binary.LittleEndian.Uint16(extra[2:]))
		extra = extra[4:]
		if n > len(extra) {
			return 0, 0, errors.New("truncated ZIP extra field")
		}
		data := extra[:n]
		extra = extra[n:]
		if tag != unixID {
			continue
		}
		if len(data) == 0 {
			return 0, 0, errors.New("empty ZIP ownership field")
		}
		if data[0] != 1 {
			continue
		}
		data = data[1:]
		var ids [2]int
		for i := range ids {
			if len(data) == 0 || data[0] == 0 || int(data[0]) >= len(data) {
				return 0, 0, errors.New("invalid ZIP ownership field")
			}
			size := int(data[0])
			var v uint64
			for j := size; j > 0; j-- {
				v = v<<8 | uint64(data[j])
				if v > math.MaxUint32 || v > math.MaxInt {
					return 0, 0, errors.New("ZIP owner ID out of range")
				}
			}
			ids[i] = int(v)
			data = data[1+size:]
		}
		return ids[0], ids[1], nil
	}
	return 0, 0, nil
}

// Reject traversal before cleaning. ZIP member names are relative slash paths,
// even on Windows.
func cleanName(name string) (string, error) {
	clean := path.Clean(name)
	if strings.HasPrefix(name, "/") || strings.ContainsAny(name, "\\\x00") || strings.Contains("/"+name+"/", "/../") || (len(clean) > 1 && clean[1] == ':') {
		return "", fmt.Errorf("unsafe ZIP path %q", name)
	}
	return clean, nil
}

// Walk calls visit once per member. Only regular files have a non-nil file.
// Keeping them unopened lets compact streams supply a digest in place of data.
func Walk(ra io.ReaderAt, visit func(*tar.Header, *zip.File) error) error {
	var size int64
	switch r := ra.(type) {
	case interface{ Size() int64 }:
		size = r.Size()
	case interface{ Stat() (fs.FileInfo, error) }:
		info, err := r.Stat()
		if err != nil {
			return err
		}
		size = info.Size()
	default:
		return errors.New("ZIP reader needs the archive size")
	}
	zr, err := zip.NewReader(ra, size)
	if err != nil {
		return err
	}
	seen := make(map[string]bool)
	parents := make(map[string]bool)
	for _, f := range zr.File {
		name, err := cleanName(f.Name)
		if err != nil {
			return err
		}
		if f.Flags&1 != 0 {
			return fmt.Errorf("encrypted ZIP entry %q", name)
		}
		if f.Method != zip.Store && f.Method != zip.Deflate {
			return fmt.Errorf("unsupported ZIP compression method %d for %q", f.Method, name)
		}
		if f.Method == zip.Store && f.CompressedSize64 != f.UncompressedSize64 {
			return fmt.Errorf("inconsistent sizes for stored ZIP entry %q", name)
		}
		if f.UncompressedSize64 > math.MaxInt64 {
			return fmt.Errorf("oversized ZIP entry %q", name)
		}
		mode := f.Mode()
		if name == "." && mode.IsDir() {
			continue
		}
		if _, ok := seen[name]; ok || name == "." || (parents[name] && !mode.IsDir()) {
			return fmt.Errorf("duplicate or conflicting ZIP path %q", name)
		}
		for dir := path.Dir(name); dir != "." && !parents[dir]; dir = path.Dir(dir) {
			if isDir, ok := seen[dir]; ok && !isDir {
				return fmt.Errorf("ZIP path %q below non-directory %q", name, dir)
			}
			parents[dir] = true
		}
		seen[name] = mode.IsDir()
		hdr, err := tar.FileInfoHeader(f.FileInfo(), "")
		if err != nil {
			return fmt.Errorf("ZIP entry %q: %w", name, err)
		}
		hdr.Name = name
		hdr.ModTime = f.Modified.UTC()
		hdr.Uid, hdr.Gid, err = ownership(f.Extra)
		if err != nil {
			return fmt.Errorf("ZIP entry %q: %w", name, err)
		}
		var content *zip.File
		switch mode.Type() {
		case fs.ModeDir:
			if f.UncompressedSize64 != 0 || f.CRC32 != 0 {
				return fmt.Errorf("nonempty ZIP directory %q", name)
			}
			hdr.Name += "/"
		case fs.ModeSymlink:
			if f.UncompressedSize64 > 65535 {
				return fmt.Errorf("oversized ZIP symlink %q", name)
			}
			var target strings.Builder
			if err := Read(f, func(r io.Reader) error {
				_, err := io.Copy(&target, r)
				return err
			}); err != nil {
				return err
			}
			hdr.Linkname = target.String()
			if hdr.Linkname == "" || strings.ContainsRune(hdr.Linkname, 0) {
				return fmt.Errorf("invalid ZIP symlink %q", name)
			}
		case 0:
			content = f
		default:
			return fmt.Errorf("unsupported ZIP entry type %s for %q", mode.Type(), name)
		}
		if err := visit(hdr, content); err != nil {
			return fmt.Errorf("ZIP entry %q: %w", name, err)
		}
	}
	return nil
}

// Read drains the file through EOF to verify its length and CRC even when
// the layer writer only consumes the declared size or skips a duplicate.
func Read(f *zip.File, consume func(io.Reader) error) error {
	r, err := f.Open()
	if err != nil {
		return err
	}
	defer r.Close()
	// archive/zip treats a zero CRC without a data descriptor as missing.
	// Check it explicitly for nonempty members in that case.
	var content io.Reader = r
	var zeroCRC hash.Hash32
	if f.CRC32 == 0 && f.Flags&8 == 0 && f.UncompressedSize64 != 0 {
		zeroCRC = crc32.NewIEEE()
		content = io.TeeReader(r, zeroCRC)
	}
	if err := consume(content); err != nil {
		return err
	}
	if _, err = io.Copy(io.Discard, content); err != nil {
		return err
	}
	if zeroCRC != nil && zeroCRC.Sum32() != 0 {
		return zip.ErrChecksum
	}
	return nil
}
