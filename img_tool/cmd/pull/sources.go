package pull

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	imgreferrers "github.com/bazel-contrib/rules_img/img_tool/pkg/referrers"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/registryopts"
)

// The commands that resolve the referrers of pulled images (here, and
// sync-oci-ref-graph) name the places an image can be fetched from as sources:
// repository@registry, tried in order until one has what is asked for.

// SourceRepository returns the repository of a source in the format
// repository@registry.
func SourceRepository(source string) (name.Repository, error) {
	i := strings.LastIndex(source, "@")
	if i < 0 {
		return name.Repository{}, fmt.Errorf("invalid source %q, want repository@registry", source)
	}
	repository, registry := source[:i], source[i+1:]
	repo, err := name.NewRepository(fmt.Sprintf("%s/%s", registry, repository), registryopts.NameOptions()...)
	if err != nil {
		return name.Repository{}, fmt.Errorf("invalid source %q: %w", source, err)
	}
	return repo, nil
}

// FetchManifestFromSources returns the manifest (or index) with the given digest from the first
// source that has it. go-containerregistry checks its content against the digest, so it doesn't
// matter which source that is.
func FetchManifestFromSources(ctx context.Context, digest string, sources []string, options imgreferrers.Options) ([]byte, error) {
	var lastErr error
	for _, source := range sources {
		repo, err := SourceRepository(source)
		if err != nil {
			return nil, err
		}
		descriptor, err := remote.Get(repo.Digest(digest), append([]remote.Option{remote.WithContext(ctx)}, options.Remote...)...)
		if err == nil {
			return descriptor.Manifest, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no sources")
	}
	return nil, lastErr
}

// DiscoverFromSources discovers the referrers of subject (see imgreferrers.Discover) from the
// first source that answers.
func DiscoverFromSources(ctx context.Context, subject string, artifactTypes, sources []string, options imgreferrers.Options) (map[string][]string, error) {
	var lastErr error
	for _, source := range sources {
		repo, err := SourceRepository(source)
		if err != nil {
			return nil, err
		}
		found, err := imgreferrers.Discover(ctx, repo, subject, artifactTypes, options)
		if err == nil {
			return found, nil
		}
		lastErr = err
		fmt.Fprintf(os.Stderr, "Warning: failed to discover referrers from %s: %v\n", source, err)
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no sources")
	}
	return nil, fmt.Errorf("discovering referrers of %s from all sources: %w", subject, lastErr)
}

// RemoteBlobReader reads blobs from the first of sources that has them, or returns nil without
// sources.
func RemoteBlobReader(ctx context.Context, sources []string, options imgreferrers.Options) (func(v1.Descriptor) ([]byte, error), error) {
	if len(sources) == 0 {
		return nil, nil
	}
	var readers []func(v1.Descriptor) ([]byte, error)
	for _, source := range sources {
		repo, err := SourceRepository(source)
		if err != nil {
			return nil, err
		}
		readers = append(readers, imgreferrers.RemoteLayers(ctx, repo, options))
	}
	return func(layer v1.Descriptor) ([]byte, error) {
		var lastErr error
		for _, read := range readers {
			data, err := read(layer)
			if err == nil {
				return data, nil
			}
			lastErr = err
		}
		return nil, lastErr
	}, nil
}
