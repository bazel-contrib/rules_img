package registryopts

import (
	"context"
	"net/http"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
)

// BlobObserver receives registry responses that account for blob transfers.
// Repository names include the registry host, as in BlobRepository.
type BlobObserver interface {
	// BlobPresent reports a blob found or mounted without an upload.
	BlobPresent(repository, digest string)
	// BlobCommitted reports a successful upload of the blob.
	BlobCommitted(repository, digest string)
	// ManifestPresent reports a manifest confirmed by digest.
	ManifestPresent(repository, digest string)
}

// BlobRepository names repo the way a BlobObserver is told about it: the
// registry host go-containerregistry addresses its requests to, then the
// repository path.
func BlobRepository(repo name.Repository) string {
	return repo.RegistryStr() + "/" + repo.RepositoryStr()
}

type blobObserverKey struct{}

// WithBlobObserver returns a context that has the registry transport (any
// transport installed with [Options.WithTransport]) report the results of
// blob uploads, mounts and existence checks to observer.
//
// go-containerregistry hands the context of a push to every request it makes
// for it, which is how a transport shared by every push of a deploy tells one
// push's requests from another's.
func WithBlobObserver(ctx context.Context, observer BlobObserver) context.Context {
	if observer == nil {
		return ctx
	}
	return context.WithValue(ctx, blobObserverKey{}, observer)
}

// wrapBlobObserver reports the blobs a registry has to the BlobObserver in a
// request's context, if there is one. It doesn't change any request.
func wrapBlobObserver(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return &blobObserverTransport{inner: base}
}

type blobObserverTransport struct {
	inner http.RoundTripper
}

func (t *blobObserverTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.inner.RoundTrip(req)
	if err != nil || resp == nil {
		return resp, err
	}
	observer, ok := req.Context().Value(blobObserverKey{}).(BlobObserver)
	if !ok {
		return resp, err
	}
	observeResponse(observer, req, resp)
	return resp, err
}

// observeResponse uses the final status of a redirect chain with the original
// registry URL. The last hop may be an object store with no registry path.
func observeResponse(observer BlobObserver, req *http.Request, resp *http.Response) {
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return
	}
	for req.Response != nil && req.Response.Request != nil {
		req = req.Response.Request
	}
	host, path, ok := registryPath(req)
	if !ok {
		return
	}
	switch {
	case req.Method == http.MethodHead && resp.StatusCode == http.StatusOK:
		if repo, digest, ok := cutLast(path, "/blobs/"); ok && repo != "" && isDigest(digest) {
			observer.BlobPresent(host+"/"+repo, digest)
		}
		// Only a matching digest confirms the child that the pusher skips.
		// A tag may still refer to the previous version of an image.
		if repo, digest, ok := cutLast(path, "/manifests/"); ok && repo != "" && isDigest(digest) && digest == resp.Header.Get("Docker-Content-Digest") {
			observer.ManifestPresent(host+"/"+repo, digest)
		}
	case req.Method == http.MethodPost && resp.StatusCode == http.StatusCreated:
		repo, ok := strings.CutSuffix(strings.TrimSuffix(path, "/"), "/blobs/uploads")
		if digest := req.URL.Query().Get("mount"); ok && repo != "" && digest != "" {
			observer.BlobPresent(host+"/"+repo, digest)
		}
	case req.Method == http.MethodPut && resp.StatusCode == http.StatusCreated:
		repo, id, ok := cutLast(path, "/blobs/uploads/")
		if digest := req.URL.Query().Get("digest"); ok && repo != "" && id != "" && isDigest(digest) {
			observer.BlobCommitted(host+"/"+repo, digest)
		}
	}
}

// isDigest distinguishes a digest from a tag or a nested path.
func isDigest(s string) bool {
	return strings.Contains(s, ":") && !strings.Contains(s, "/")
}

// registryPath returns the host of a request and its path below /v2/, and
// reports whether it is a registry API request at all.
func registryPath(req *http.Request) (host, path string, ok bool) {
	if req.URL == nil {
		return "", "", false
	}
	path, ok = strings.CutPrefix(req.URL.Path, "/v2/")
	return req.URL.Host, path, ok
}

// cutLast is strings.Cut around the last occurrence of sep, as a repository
// name may itself contain "/blobs/".
func cutLast(s, sep string) (before, after string, found bool) {
	i := strings.LastIndex(s, sep)
	if i < 0 {
		return s, "", false
	}
	return s[:i], s[i+len(sep):], true
}
