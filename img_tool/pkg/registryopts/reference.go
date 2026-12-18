package registryopts

import (
	"fmt"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
)

// NewRepository keeps an explicit registry separate from its repository. Parsing
// host + "/" + repository as one reference would make a host such as "registry"
// a Docker Hub namespace. Registry.Repo joins path elements without validation.
func NewRepository(registry, repository string) (name.Repository, error) {
	// Push destinations and cross-mount hints may include a repository prefix.
	host, prefix, _ := strings.Cut(registry, "/")
	reg, err := name.NewRegistry(host, NameOptions(name.StrictValidation)...)
	if err != nil {
		return name.Repository{}, fmt.Errorf("invalid registry %q: %w", registry, err)
	}
	if prefix = strings.TrimSuffix(prefix, "/"); prefix != "" {
		repository = prefix + "/" + repository
	}
	return RepositoryOn(reg, repository)
}

// RepositoryOn validates a repository path without changing the registry's
// transport options. The server gateway supplies its own upstream registry.
func RepositoryOn(reg name.Registry, repository string) (name.Repository, error) {
	// Validate against an unambiguous registry, not the caller's host. Reject
	// paths Repo would clean: the transport must address the path we checked.
	if _, err := name.NewRepository("registry.invalid/" + repository); err != nil {
		return name.Repository{}, err
	}
	for part := range strings.SplitSeq(repository, "/") {
		if part == "" || part == "." || part == ".." {
			return name.Repository{}, fmt.Errorf("invalid repository path %q", repository)
		}
	}
	return reg.Repo(repository), nil
}

// NewTag validates a bare tag before attaching it to the explicit repository.
func NewTag(host, repository, tag string) (name.Tag, error) {
	repo, err := NewRepository(host, repository)
	if err != nil {
		return name.Tag{}, err
	}
	checked, err := name.NewTag("registry.invalid/validation:"+tag, name.StrictValidation)
	if err != nil || checked.TagStr() != tag {
		return name.Tag{}, fmt.Errorf("invalid tag %q", tag)
	}
	return repo.Tag(tag), nil
}

// NewDigest validates a digest before attaching it to the explicit repository.
func NewDigest(host, repository, digest string) (name.Digest, error) {
	repo, err := NewRepository(host, repository)
	if err != nil {
		return name.Digest{}, err
	}
	if _, err := v1.NewHash(digest); err != nil {
		return name.Digest{}, fmt.Errorf("invalid digest %q: %w", digest, err)
	}
	return repo.Digest(digest), nil
}

// DisplayRepository joins a configured registry and repository for reporting.
// Keep the user's spelling (e.g. docker.io/app), not the canonical transport
// name. Use NewRepository for registry I/O; a bare host can look like a namespace.
func DisplayRepository(registry, repository string) string {
	return strings.TrimRight(registry, "/") + "/" + repository
}

// CheckRoundTrip checks that a consumer of a serialized reference will resolve
// it to the intended registry and repository. Do not use this for registry I/O:
// a typed reference can address a single-label host without ambiguity.
func CheckRoundTrip(repo name.Repository, spelling string) error {
	parsed, err := name.NewRepository(spelling)
	if err != nil || parsed.RegistryStr() != repo.RegistryStr() || parsed.RepositoryStr() != repo.RepositoryStr() {
		return fmt.Errorf("registry %q cannot round-trip in the image name %q: a consumer may interpret it as a Docker Hub namespace; use a dotted host, host:port, or localhost", repo.RegistryStr(), spelling)
	}
	return nil
}
