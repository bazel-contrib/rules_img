package layer

import (
	"archive/tar"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bazel-contrib/rules_img/img_tool/pkg/basemeta"
)

// FileMetadata represents the metadata that can be set on files in a layer
type FileMetadata struct {
	Mode       *string           `json:"mode,omitempty"`
	Uid        *int              `json:"uid,omitempty"`
	Gid        *int              `json:"gid,omitempty"`
	Uname      *string           `json:"uname,omitempty"`
	Gname      *string           `json:"gname,omitempty"`
	Mtime      *string           `json:"mtime,omitempty"`
	PAXRecords map[string]string `json:"pax_records,omitempty"`
	// PAXRecordsBase64 holds PAX records whose values are standard base64
	// (with padding). JSON strings decode to UTF-8, so binary values such as
	// SCHILY.xattr.security.capability can only arrive this way.
	PAXRecordsBase64 map[string]string `json:"pax_records_base64,omitempty"`
}

// parseFileMetadata decodes one JSON metadata object and folds the base64
// PAX records into PAXRecords.
func parseFileMetadata(jsonStr string) (*FileMetadata, error) {
	var metadata FileMetadata
	if err := json.Unmarshal([]byte(jsonStr), &metadata); err != nil {
		return nil, err
	}
	if len(metadata.PAXRecordsBase64) == 0 {
		return &metadata, nil
	}
	if metadata.PAXRecords == nil {
		metadata.PAXRecords = make(map[string]string, len(metadata.PAXRecordsBase64))
	}
	for k, encoded := range metadata.PAXRecordsBase64 {
		if _, exists := metadata.PAXRecords[k]; exists {
			return nil, fmt.Errorf("PAX record %q is set in both pax_records and pax_records_base64", k)
		}
		value, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return nil, fmt.Errorf("pax_records_base64[%q]: %w", k, err)
		}
		metadata.PAXRecords[k] = string(value)
	}
	metadata.PAXRecordsBase64 = nil
	return &metadata, nil
}

// LayerMetadata holds all metadata configuration for a layer
type LayerMetadata struct {
	Defaults *FileMetadata
	// defaultsWithoutUserXattrs is Defaults minus its user.* xattrs, applied to
	// entries that cannot carry them (see userXattrsAllowed).
	defaultsWithoutUserXattrs *FileMetadata
	FileOverrides             map[string]*FileMetadata
	usageCounts               map[string]int // tracks how many times each FileOverride entry is used
}

// ParseLayerMetadata parses the default metadata and file-specific metadata
func ParseLayerMetadata(defaultJSON string, fileMetadata map[string]string) (*LayerMetadata, error) {
	result := &LayerMetadata{
		FileOverrides: make(map[string]*FileMetadata),
		usageCounts:   make(map[string]int),
	}

	// Parse default metadata if provided
	if defaultJSON != "" {
		defaults, err := parseFileMetadata(defaultJSON)
		if err != nil {
			return nil, fmt.Errorf("invalid default metadata JSON: %w", err)
		}
		result.Defaults = defaults
		result.defaultsWithoutUserXattrs = withoutUserXattrs(defaults)
	}

	// Parse file-specific metadata
	for path, jsonStr := range fileMetadata {
		metadata, err := parseFileMetadata(jsonStr)
		if err != nil {
			return nil, fmt.Errorf("invalid metadata JSON for path %s: %w", path, err)
		}
		if strings.HasPrefix(path, "/") {
			return nil, fmt.Errorf("file path %s should not start with a slash", path)
		}
		original := path
		path = basemeta.NormalizePath(path)
		if _, exists := result.FileOverrides[path]; exists {
			return nil, fmt.Errorf("file metadata for %s conflicts with another entry for the same path", original)
		}
		result.FileOverrides[path] = metadata
		result.usageCounts[path] = 0 // initialize usage counter
	}

	return result, nil
}

// ApplyToHeader applies the metadata to a tar header, with file-specific overrides taking precedence
// This implements the tree.MetadataProvider interface
func (lm *LayerMetadata) ApplyToHeader(hdr *tar.Header, pathInImage string) error {
	// First apply defaults
	if lm.Defaults != nil {
		defaults := lm.Defaults
		if !userXattrsAllowed(hdr.Typeflag) {
			defaults = lm.defaultsWithoutUserXattrs
		}
		if err := applyFileMetadata(hdr, defaults); err != nil {
			return fmt.Errorf("applying default metadata: %w", err)
		}
	}

	// Then apply file-specific overrides
	if fileMetadata, ok := lm.FileOverrides[pathInImage]; ok {
		lm.usageCounts[pathInImage]++ // increment usage counter
		if err := applyFileMetadata(hdr, fileMetadata); err != nil {
			return fmt.Errorf("applying metadata for %s: %w", pathInImage, err)
		}
	}

	return nil
}

const userXattrPrefix = "SCHILY.xattr.user."

// userXattrsAllowed reports whether Linux lets an entry of this type carry
// user.* xattrs. xattr(7) restricts them to regular files and directories; on a
// symlink, device or FIFO, lsetxattr fails with EPERM. Defaults, which apply to
// every entry, skip them there. A per-file override is applied as written.
func userXattrsAllowed(typeflag byte) bool {
	switch typeflag {
	case tar.TypeSymlink, tar.TypeChar, tar.TypeBlock, tar.TypeFifo:
		return false
	}
	return true
}

// withoutUserXattrs returns metadata itself if it sets no user.* xattr, and
// otherwise a copy without them.
func withoutUserXattrs(metadata *FileMetadata) *FileMetadata {
	var kept map[string]string
	for k, v := range metadata.PAXRecords {
		if strings.HasPrefix(k, userXattrPrefix) {
			continue
		}
		if kept == nil {
			kept = make(map[string]string, len(metadata.PAXRecords))
		}
		kept[k] = v
	}
	if len(kept) == len(metadata.PAXRecords) {
		return metadata
	}
	stripped := *metadata
	stripped.PAXRecords = kept
	return &stripped
}

func (lm *LayerMetadata) applyToGeneratedHeader(hdr *tar.Header) error {
	name := strings.TrimSuffix(hdr.Name, "/")
	if hdr.Typeflag != tar.TypeDir {
		return lm.ApplyToHeader(hdr, name)
	}
	// File defaults such as mode 0644 must not make parent directories
	// unsearchable. Keep their mode/owner unless explicitly overridden.
	if lm.Defaults != nil {
		if err := applyFileMetadata(hdr, &FileMetadata{Mtime: lm.Defaults.Mtime}); err != nil {
			return err
		}
	}
	if override, ok := lm.FileOverrides[name]; ok {
		lm.markUsed(name)
		return applyFileMetadata(hdr, override)
	}
	return nil
}

// markUsed records that a file metadata override was applied, so
// VerifyAllFileMetadataUsed does not report it as unused. Callers that apply an
// override themselves (rather than going through ApplyToHeader) must call this.
func (lm *LayerMetadata) markUsed(pathInImage string) {
	if lm == nil {
		return
	}
	lm.usageCounts[pathInImage]++
}

// VerifyAllFileMetadataUsed checks if all file metadata entries have been used at least once
// Returns an error if any entries are unused, listing all unused paths
func (lm *LayerMetadata) VerifyAllFileMetadataUsed() error {
	if lm == nil || len(lm.FileOverrides) == 0 {
		return nil // no file metadata to verify
	}

	var unusedPaths []string
	for path, count := range lm.usageCounts {
		if count == 0 {
			unusedPaths = append(unusedPaths, path)
		}
	}

	if len(unusedPaths) > 0 {
		slices.Sort(unusedPaths) // sort for consistent error messages
		if len(unusedPaths) == 1 {
			return fmt.Errorf("unused file metadata for path: %s", unusedPaths[0])
		} else {
			return fmt.Errorf("unused file metadata for paths: %s", strings.Join(unusedPaths, ", "))
		}
	}

	return nil
}

// applyFileMetadata applies metadata fields to a tar header
func applyFileMetadata(hdr *tar.Header, metadata *FileMetadata) error {
	if metadata.Mode != nil {
		mode, err := strconv.ParseInt(*metadata.Mode, 8, 64)
		if err != nil {
			return fmt.Errorf("invalid mode %s: %w", *metadata.Mode, err)
		}
		hdr.Mode = mode
	}

	if metadata.Uid != nil {
		hdr.Uid = *metadata.Uid
	}

	if metadata.Gid != nil {
		hdr.Gid = *metadata.Gid
	}

	if metadata.Uname != nil {
		hdr.Uname = *metadata.Uname
	}

	if metadata.Gname != nil {
		hdr.Gname = *metadata.Gname
	}

	if metadata.Mtime != nil {
		t, err := time.Parse(time.RFC3339, *metadata.Mtime)
		if err != nil {
			return fmt.Errorf("invalid mtime %s: %w", *metadata.Mtime, err)
		}
		hdr.ModTime = t
	}

	if metadata.PAXRecords != nil {
		if hdr.PAXRecords == nil {
			hdr.PAXRecords = make(map[string]string)
		}
		for k, v := range metadata.PAXRecords {
			hdr.PAXRecords[k] = v
		}
	}

	return nil
}
