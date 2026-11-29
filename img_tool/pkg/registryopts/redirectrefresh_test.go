package registryopts

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
)

// presigningRegistry models a registry backed by object storage: every request
// to the registry host answers with a redirect to a freshly signed URL on
// locationHost (generation 1, 2, ...), and the storage host answers 403 for any
// generation accepted rejects. It records what each host saw.
type presigningRegistry struct {
	locationHost string
	accepted     func(generation int) bool
	// registryStatus, when non-zero, makes the registry answer that status
	// instead of a redirect from the second request on.
	registryStatus int

	mu               sync.Mutex
	registryRequests []*http.Request
	storageRequests  []*http.Request
}

func (p *presigningRegistry) RoundTrip(req *http.Request) (*http.Response, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	resp := &http.Response{Header: http.Header{}, Body: http.NoBody, Request: req}
	if req.URL.Host == "registry.test" {
		p.registryRequests = append(p.registryRequests, req)
		if p.registryStatus != 0 && len(p.registryRequests) > 1 {
			resp.StatusCode = p.registryStatus
			return resp, nil
		}
		resp.StatusCode = http.StatusTemporaryRedirect
		resp.Header.Set("Location", "https://"+p.locationHost+"/data?X-Amz-Signature="+strconv.Itoa(len(p.registryRequests)))
		return resp, nil
	}
	p.storageRequests = append(p.storageRequests, req)
	generation, _ := strconv.Atoi(req.URL.Query().Get("X-Amz-Signature"))
	if !p.accepted(generation) {
		resp.StatusCode = http.StatusForbidden
		resp.Body = io.NopCloser(strings.NewReader("Request has expired (generation " + strconv.Itoa(generation) + ")"))
		return resp, nil
	}
	resp.StatusCode = http.StatusOK
	resp.Body = io.NopCloser(strings.NewReader("blob"))
	return resp, nil
}

func (p *presigningRegistry) counts() (registryRequests, storageRequests int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.registryRequests), len(p.storageRequests)
}

// redirectClient sends requests the way go-cr does: net/http follows the
// redirects, above go-cr's own transports, above the wrapper under test.
func redirectClient(inner http.RoundTripper) *http.Client {
	return &http.Client{Transport: transport.NewUserAgent(transport.NewRetry(wrapRedirectRefresh(inner, 0)), "")}
}

func doRequest(t *testing.T, client *http.Client, method string) (int, string) {
	t.Helper()
	req := request(t, context.Background(), method, "https://registry.test/v2/foo/blobs/sha256:ab")
	req.Header.Set("Authorization", "Bearer registry-token")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s: %v", method, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading body: %v", err)
	}
	return resp.StatusCode, string(body)
}

func TestRedirectRefreshReplacesARejectedPresignedURL(t *testing.T) {
	for _, method := range []string{http.MethodHead, http.MethodGet} {
		t.Run(method, func(t *testing.T) {
			world := &presigningRegistry{
				locationHost: "bucket.s3.test",
				accepted:     func(generation int) bool { return generation > 1 },
			}
			status, _ := doRequest(t, redirectClient(world), method)
			if status != http.StatusOK {
				t.Fatalf("status = %d, want 200 from the fresh URL", status)
			}
			registryRequests, storageRequests := world.counts()
			if registryRequests != 2 || storageRequests != 2 {
				t.Fatalf("registry/storage requests = %d/%d, want 2/2", registryRequests, storageRequests)
			}
			for _, req := range world.registryRequests {
				if req.Method != method || req.Header.Get("Authorization") != "Bearer registry-token" {
					t.Fatalf("registry request %s with Authorization %q, want %s with the registry token", req.Method, req.Header.Get("Authorization"), method)
				}
			}
			for _, req := range world.storageRequests {
				if req.Method != method || req.Header.Get("Authorization") != "" {
					t.Fatalf("storage request %s with Authorization %q, want %s without credentials", req.Method, req.Header.Get("Authorization"), method)
				}
			}
			if got := world.storageRequests[1].URL.Query().Get("X-Amz-Signature"); got != "2" {
				t.Fatalf("second storage request used signature %q, want the fresh one (2)", got)
			}
		})
	}
}

func TestRedirectRefreshGivesUpWithTheOriginal403(t *testing.T) {
	world := &presigningRegistry{
		locationHost: "bucket.s3.test",
		accepted:     func(int) bool { return false },
	}
	status, body := doRequest(t, redirectClient(world), http.MethodGet)
	if status != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", status)
	}
	if body != "Request has expired (generation 1)" {
		t.Fatalf("body = %q, want the original 403's body", body)
	}
	registryRequests, storageRequests := world.counts()
	if want := 1 + redirectRefreshAttempts; registryRequests != want || storageRequests != want {
		t.Fatalf("registry/storage requests = %d/%d, want %d/%d", registryRequests, storageRequests, want, want)
	}
}

// Following a redirect inside the transport bypasses the client's CheckRedirect,
// so a fresh redirect to a host the client never approved is not followed.
func TestRedirectRefreshDoesNotFollowToAnotherHost(t *testing.T) {
	world := &presigningRegistry{
		locationHost: "bucket.s3.test",
		accepted:     func(generation int) bool { return generation > 1 },
	}
	inner := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		resp, err := world.RoundTrip(req)
		if req.URL.Host == "registry.test" && len(world.registryRequests) > 1 {
			resp.Header.Set("Location", "https://169.254.169.254/latest/meta-data?X-Amz-Signature=2")
		}
		return resp, err
	})
	status, _ := doRequest(t, redirectClient(inner), http.MethodHead)
	if status != http.StatusForbidden {
		t.Fatalf("status = %d, want the original 403", status)
	}
	registryRequests, storageRequests := world.counts()
	if registryRequests != 2 || storageRequests != 1 {
		t.Fatalf("registry/storage requests = %d/%d, want 2/1 (the other host must not be contacted)", registryRequests, storageRequests)
	}
}

func TestRedirectRefreshStopsWhenTheRegistryDoesNotRedirect(t *testing.T) {
	world := &presigningRegistry{
		locationHost:   "bucket.s3.test",
		accepted:       func(int) bool { return false },
		registryStatus: http.StatusUnauthorized,
	}
	status, body := doRequest(t, redirectClient(world), http.MethodGet)
	if status != http.StatusForbidden || body != "Request has expired (generation 1)" {
		t.Fatalf("status/body = %d/%q, want the original 403", status, body)
	}
	registryRequests, storageRequests := world.counts()
	if registryRequests != 2 || storageRequests != 1 {
		t.Fatalf("registry/storage requests = %d/%d, want 2/1", registryRequests, storageRequests)
	}
}

func TestRedirectRefreshLeavesOtherResponsesAlone(t *testing.T) {
	var calls int
	forbidden := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{}, Body: http.NoBody, Request: req}, nil
	})
	rt := wrapRedirectRefresh(forbidden, 0)

	// A 403 from the registry itself is not a redirect hop.
	resp, err := rt.RoundTrip(request(t, context.Background(), http.MethodHead, "https://registry.test/v2/foo/blobs/sha256:ab"))
	if err != nil || resp.StatusCode != http.StatusForbidden || calls != 1 {
		t.Fatalf("registry 403: status %v, err %v, calls %d; want it returned untouched after 1 call", resp.StatusCode, err, calls)
	}

	// A hop of a write is never re-sent.
	calls = 0
	origin := request(t, context.Background(), http.MethodPut, "https://registry.test/v2/foo/blobs/uploads/1")
	hop := request(t, context.Background(), http.MethodPut, "https://bucket.s3.test/data")
	hop.Response = &http.Response{StatusCode: http.StatusTemporaryRedirect, Header: http.Header{"Location": {hop.URL.String()}}, Request: origin}
	resp, err = rt.RoundTrip(hop)
	if err != nil || resp.StatusCode != http.StatusForbidden || calls != 1 {
		t.Fatalf("PUT hop 403: status %v, err %v, calls %d; want it returned untouched after 1 call", resp.StatusCode, err, calls)
	}
}

// objectStoreRegistry serves an in-memory OCI registry on registry.test. When
// redirect is set, its blob reads answer with a redirect to bucket.s3.test, which
// serves the blob, except that the first URL signed for every blob is rejected
// with 403 -- as if it had expired before it was used.
type objectStoreRegistry struct {
	handler  http.Handler
	redirect bool

	mu          sync.Mutex
	signed      map[string]int
	rejected    int
	uploads     int
	storageAuth []string
}

func newObjectStoreRegistry() *objectStoreRegistry {
	return &objectStoreRegistry{handler: registry.New(), signed: map[string]int{}}
}

func (o *objectStoreRegistry) serve(req *http.Request, path, rawQuery string) *http.Response {
	serverReq := req.Clone(req.Context())
	serverReq.URL = &url.URL{Scheme: "https", Host: "registry.test", Path: path, RawQuery: rawQuery}
	serverReq.Host = "registry.test"
	if serverReq.Body == nil {
		serverReq.Body = http.NoBody
	}
	recorder := httptest.NewRecorder()
	o.handler.ServeHTTP(recorder, serverReq)
	resp := recorder.Result()
	resp.Request = req
	return resp
}

func (o *objectStoreRegistry) RoundTrip(req *http.Request) (*http.Response, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	read := req.Method == http.MethodGet || req.Method == http.MethodHead
	switch {
	case req.URL.Host == "bucket.s3.test":
		o.storageAuth = append(o.storageAuth, req.Header.Get("Authorization"))
		if req.URL.Query().Get("generation") == "1" {
			o.rejected++
			return &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{}, Body: http.NoBody, Request: req}, nil
		}
		return o.serve(req, req.URL.Query().Get("path"), ""), nil
	case o.redirect && read && strings.Contains(req.URL.Path, "/blobs/sha256:"):
		o.signed[req.URL.Path]++
		location := url.URL{Scheme: "https", Host: "bucket.s3.test", Path: "/data", RawQuery: url.Values{
			"path":       {req.URL.Path},
			"generation": {strconv.Itoa(o.signed[req.URL.Path])},
		}.Encode()}
		resp := &http.Response{StatusCode: http.StatusTemporaryRedirect, Header: http.Header{}, Body: http.NoBody, Request: req}
		resp.Header.Set("Location", location.String())
		return resp, nil
	default:
		if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/blobs/uploads/") {
			o.uploads++
		}
		return o.serve(req, req.URL.Path, req.URL.RawQuery), nil
	}
}

// The shape of bazel-contrib/rules_img#901 end to end: re-pushing an image whose
// blobs a registry already has, while the pre-signed URLs its existence checks
// redirect to are rejected, must still find the blobs instead of failing the push.
func TestPushSurvivesRejectedPresignedBlobURLs(t *testing.T) {
	t.Setenv(EnvRetryMaxAttempts, "1")
	image, err := random.Image(256, 3)
	if err != nil {
		t.Fatalf("building test image: %v", err)
	}
	ref, err := name.NewTag("registry.test/app:latest")
	if err != nil {
		t.Fatalf("NewTag: %v", err)
	}
	store := newObjectStoreRegistry()
	opts := Default().WithTransport(store).Remote()
	if err := remote.Write(ref, image, opts...); err != nil {
		t.Fatalf("initial push: %v", err)
	}

	// A new tag, so go-cr checks every blob instead of finding the manifest.
	retag, err := name.NewTag("registry.test/app:again")
	if err != nil {
		t.Fatalf("NewTag: %v", err)
	}
	store.redirect = true
	store.uploads = 0
	if err := remote.Write(retag, image, opts...); err != nil {
		t.Fatalf("re-push with rejected pre-signed URLs: %v", err)
	}
	if store.rejected == 0 {
		t.Fatalf("no pre-signed URL was rejected; the test did not exercise the refresh")
	}
	if store.uploads != 0 {
		t.Fatalf("re-push started %d uploads, want 0 (every blob exists)", store.uploads)
	}

	// Pulling the layers goes through the same redirects.
	pulled, err := remote.Image(ref, opts...)
	if err != nil {
		t.Fatalf("remote.Image: %v", err)
	}
	layers, err := pulled.Layers()
	if err != nil {
		t.Fatalf("Layers: %v", err)
	}
	for _, layer := range layers {
		rc, err := layer.Compressed()
		if err != nil {
			t.Fatalf("Compressed: %v", err)
		}
		if _, err := io.Copy(io.Discard, rc); err != nil {
			t.Fatalf("reading layer: %v", err)
		}
		rc.Close()
	}
	for _, auth := range store.storageAuth {
		if auth != "" {
			t.Fatalf("a storage request carried Authorization %q, want none", auth)
		}
	}
}
