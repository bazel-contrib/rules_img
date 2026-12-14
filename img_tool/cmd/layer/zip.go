package layer

import (
	"archive/zip"
	"crypto/sha256"
	"fmt"
	"io"
	"math"
	"os"

	"github.com/bazel-contrib/rules_img/img_tool/pkg/api"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/compactstream"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/fs/zipfs"
)

type zipSettings struct {
	store            bool
	deduplicateTrees bool
}

func writeZipLayer(out *os.File, settings zipSettings, files addFiles, imports archiveInputs, executables executables, links symlinks, empty []string,
	base baseEntries, parents bool, metadata *LayerMetadata, stream io.Writer, threshold uint64) (imageLayer, error) {
	builder := zipfs.Builder{CreateParentDirectories: parents}
	defer builder.Close()
	sink := &imageSink{builder: &builder, metadata: metadata, deduplicateTrees: settings.deduplicateTrees}
	recorder := sink.recorder().WithDeduplicate(false)
	if metadata != nil {
		builder.ParentMetadata = metadata.applyToGeneratedHeader
		recorder = recorder.WithMetadata(metadata)
	}
	if err := writeLayer(recorder, files, imports, executables, links, empty, base, parents, metadata); err != nil {
		return imageLayer{}, err
	}
	if metadata != nil {
		if err := metadata.VerifyAllFileMetadataUsed(); err != nil {
			return imageLayer{}, err
		}
	}

	var digests map[string][]byte
	if stream != nil && settings.store {
		digests = make(map[string][]byte)
	}
	hash := sha256.New()
	if err := builder.Build(io.MultiWriter(out, hash), settings.store, digests); err != nil {
		return imageLayer{}, err
	}
	size, err := out.Seek(0, io.SeekCurrent)
	if err != nil {
		return imageLayer{}, err
	}
	sum := hash.Sum(nil)
	digest := fmt.Sprintf("sha256:%x", sum)
	layer := imageLayer{mediaType: api.ZipLayer, digest: digest, diffID: digest, size: size}
	if stream != nil {
		err = compactZip(stream, out, size, sum, digests, int64(min(threshold, math.MaxInt64)))
	}
	return layer, err
}

func compactZip(stream io.Writer, image io.ReaderAt, size int64, sum []byte, digests map[string][]byte, threshold int64) error {
	var ranges []compactstream.Range
	if len(digests) > 0 {
		zr, err := zip.NewReader(image, size)
		if err != nil {
			return err
		}
		for _, f := range zr.File {
			if digest, ok := digests[f.Name]; ok {
				offset, err := f.DataOffset()
				if err != nil {
					return err
				}
				ranges = append(ranges, compactstream.Range{Offset: offset, Size: int64(f.UncompressedSize64), Digest: digest})
			}
		}
	}
	w := compactstream.NewWriter(stream, compactstream.HashAlgoSHA256, sha256.Size, compactstream.StreamCompressionZstd, compactstream.OriginalCompressionInfo{}, threshold)
	defer w.Abort()
	w.SetContentFormat(compactstream.ContentFormatZip)
	if err := w.CompressIncrementally(); err != nil {
		return err
	}
	if err := compactstream.WriteImageKnownDigest(w, io.NewSectionReader(image, 0, size), size, ranges, threshold, sum); err != nil {
		return err
	}
	return w.Close()
}
