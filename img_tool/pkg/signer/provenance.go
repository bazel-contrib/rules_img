package signer

import (
	"fmt"
	"net/url"
	"strings"

	v1 "github.com/google/go-containerregistry/pkg/v1"
)

// SLSAProvenancePredicateType is the predicate type of SLSA build provenance
// v1, which the provenance target attests.
const SLSAProvenancePredicateType = "https://slsa.dev/provenance/v1"

// ResourceDescriptor is an in-toto ResourceDescriptor: a resolved dependency of
// SLSA provenance.
type ResourceDescriptor struct {
	URI         string            `json:"uri,omitempty"`
	Digest      map[string]string `json:"digest,omitempty"`
	Name        string            `json:"name,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty"`
}

// BaseImageDependency describes the base image an image was built on (as
// recorded by the pull rule) as a resolved dependency, named by its package
// URL, as the image's SBOM names images. It reports false if the build
// recorded no base image digest.
func BaseImageDependency(registries []string, repository, digest string) (ResourceDescriptor, bool, error) {
	if digest == "" || repository == "" {
		return ResourceDescriptor{}, false, nil
	}
	h, err := v1.NewHash(digest)
	if err != nil {
		return ResourceDescriptor{}, false, fmt.Errorf("the base image digest %q: %w", digest, err)
	}
	// pkg:docker/<repository>@<digest>?repository_url=<registry>, exactly as
	// the SBOM (rules_img_sbom) names pulled images.
	purl := "pkg:docker/" + escapePurlPath(repository) + "@" + h.String()
	if len(registries) > 0 && registries[0] != "" {
		purl += "?repository_url=" + url.QueryEscape(registries[0])
	}
	return ResourceDescriptor{
		URI:    purl,
		Digest: map[string]string{h.Algorithm: h.Hex},
		Name:   "base-image",
	}, true, nil
}

func escapePurlPath(repository string) string {
	segments := strings.Split(repository, "/")
	for i, s := range segments {
		segments[i] = url.PathEscape(s)
	}
	return strings.Join(segments, "/")
}
