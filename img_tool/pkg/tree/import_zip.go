package tree

import (
	"archive/tar"
	"archive/zip"
	"fmt"
	"io"
	"os"

	"github.com/bazel-contrib/rules_img/img_tool/pkg/fs/zipfs"
)

// ImportZip records the archive directly, without extracting files to disk.
func (r Recorder) ImportZip(name string) error {
	f, err := os.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	return zipfs.Walk(f, func(h *tar.Header, file *zip.File) error {
		if file == nil {
			return r.tf.WriteHeader(h)
		}
		if !r.deduplicate {
			return zipfs.Read(file, func(src io.Reader) error { return r.tf.WriteRegular(h, src) })
		}
		// ZIP members can be reopened independently. Digest before writing as
		// for tar imports, without holding a whole uncompressed member in RAM.
		digest := r.tf.ContentHasher()
		if err := zipfs.Read(file, func(src io.Reader) error {
			_, err := io.Copy(digest, src)
			return err
		}); err != nil {
			return fmt.Errorf("digesting member: %w", err)
		}
		return zipfs.Read(file, func(src io.Reader) error {
			return r.tf.WriteRegularDeduplicatedKnownHash(h, src, digest.Sum(nil))
		})
	})
}
