package registryopts

import (
	"context"
	"net/http"
	"strings"
)

// BlobObserver is told about the blobs a registry turns out to have without
// their bytes being uploaded: one that already exists in the repository, and
// one that was mounted into it from another repository. Progress reporting
// uses it to complete the blobs that never move a byte.
type BlobObserver interface {
	// BlobPresent reports that the repository (the path of a repository in
	// its registry, "team/app") has the blob with digest.
	BlobPresent(repository, digest string)
}

type blobObserverKey struct{}

// WithBlobObserver returns a context that has the registry transport (any
// transport installed with [Options.WithTransport]) report to observer the
// blobs found to exist, or mounted, by the requests made with it.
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
	if repository, digest, ok := presentBlob(req, resp.StatusCode); ok {
		observer.BlobPresent(repository, digest)
	}
	return resp, err
}

// presentBlob reports the blob a response says the registry has without an
// upload of its bytes:
//
//   - HEAD /v2/<repository>/blobs/<digest> answered 200: the blob exists.
//   - POST /v2/<repository>/blobs/uploads/?mount=<digest>&from=... answered 201:
//     the blob was mounted from another repository.
//
// An upload that completes (PUT ...?digest=<digest>, 201) isn't reported: its
// bytes were read for it, which is what reports its progress.
func presentBlob(req *http.Request, status int) (repository, digest string, ok bool) {
	if req.URL == nil {
		return "", "", false
	}
	path, isV2 := strings.CutPrefix(req.URL.Path, "/v2/")
	if !isV2 {
		return "", "", false
	}
	switch {
	case req.Method == http.MethodHead && status == http.StatusOK:
		repository, digest, found := cutLast(path, "/blobs/")
		if !found || repository == "" || !strings.Contains(digest, ":") || strings.Contains(digest, "/") {
			return "", "", false
		}
		return repository, digest, true
	case req.Method == http.MethodPost && status == http.StatusCreated:
		repository, found := strings.CutSuffix(strings.TrimSuffix(path, "/"), "/blobs/uploads")
		if !found || repository == "" {
			return "", "", false
		}
		digest := req.URL.Query().Get("mount")
		if digest == "" {
			return "", "", false
		}
		return repository, digest, true
	}
	return "", "", false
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
