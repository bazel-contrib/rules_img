package containerization

import (
	"archive/tar"
	"encoding/json"
	"fmt"
	"io"
	"maps"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

// Reference names an image root to register in the image store. Without a
// Name the daemon registers the root as "untagged@<digest>".
type Reference struct {
	Name       string
	Descriptor ocispec.Descriptor
}

// WriteReferenceArchive writes an OCI layout tar that contains only
// oci-layout and index.json, with one index entry per reference.
//
// Loading it registers the references without transferring any blob: the
// daemon's import (ImageStore.ImportOperation) looks every descriptor up in
// the content store before the archive, so it suffices that the content store
// already holds the complete graph below each root, for example after an
// ingest session. A root that is a single manifest is wrapped by the daemon in
// a synthesized index, as all Containerization image roots are indexes.
//
// The daemon cannot load an archive whose entries reach a common blob (see
// Client.LoadArchive), so pass more than one reference only for roots that
// share nothing.
func WriteReferenceArchive(w io.Writer, refs []Reference) error {
	index := ocispec.Index{
		MediaType: ocispec.MediaTypeImageIndex,
		Manifests: make([]ocispec.Descriptor, 0, len(refs)),
	}
	index.SchemaVersion = 2
	for _, ref := range refs {
		desc := ocispec.Descriptor{
			MediaType: ref.Descriptor.MediaType,
			Digest:    ref.Descriptor.Digest,
			Size:      ref.Descriptor.Size,
		}
		desc.Annotations = maps.Clone(ref.Descriptor.Annotations)
		if ref.Name != "" {
			if desc.Annotations == nil {
				desc.Annotations = map[string]string{}
			}
			desc.Annotations[AnnotationImageName] = ref.Name
			desc.Annotations[AnnotationContainerdImageName] = ref.Name
		}
		index.Manifests = append(index.Manifests, desc)
	}

	layout, err := json.Marshal(ocispec.ImageLayout{Version: ocispec.ImageLayoutVersion})
	if err != nil {
		return err
	}
	indexJSON, err := json.Marshal(index)
	if err != nil {
		return err
	}

	tw := tar.NewWriter(w)
	for _, f := range []struct {
		name string
		data []byte
	}{
		{ocispec.ImageLayoutFile, layout},
		{ocispec.ImageIndexFile, indexJSON},
	} {
		if err := tw.WriteHeader(&tar.Header{
			Typeflag: tar.TypeReg,
			Name:     f.name,
			Mode:     0o644,
			Size:     int64(len(f.data)),
			Format:   tar.FormatPAX,
		}); err != nil {
			return fmt.Errorf("writing %s header: %w", f.name, err)
		}
		if _, err := tw.Write(f.data); err != nil {
			return fmt.Errorf("writing %s: %w", f.name, err)
		}
	}
	return tw.Close()
}
