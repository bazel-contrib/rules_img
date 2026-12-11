package registryopts

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

type recordingObserver struct {
	present   []string
	committed []string
	manifests []string
}

func (o *recordingObserver) BlobPresent(repository, digest string) {
	o.present = append(o.present, repository+"@"+digest)
}

func (o *recordingObserver) BlobCommitted(repository, digest string) {
	o.committed = append(o.committed, repository+"@"+digest)
}

func (o *recordingObserver) ManifestPresent(repository, digest string) {
	o.manifests = append(o.manifests, repository+"@"+digest)
}

const observedDigest = "sha256:1110d13720997cdb8a454b0b27ac6454ecf35d8896bed0de38b31fb66954fd90"

func TestBlobObserverRegistryResponses(t *testing.T) {
	for _, tc := range []struct {
		name     string
		method   string
		url      string
		status   int
		want     string
		commit   string
		manifest string
		header   string
	}{
		{name: "existing blob", method: http.MethodHead, url: "https://reg.example.com/v2/team/app/blobs/" + observedDigest, status: http.StatusOK, want: "reg.example.com/team/app@" + observedDigest},
		{name: "registry with port", method: http.MethodHead, url: "http://localhost:5000/v2/team/app/blobs/" + observedDigest, status: http.StatusOK, want: "localhost:5000/team/app@" + observedDigest},
		{name: "repository named blobs", method: http.MethodHead, url: "https://reg.example.com/v2/team/blobs/app/blobs/" + observedDigest, status: http.StatusOK, want: "reg.example.com/team/blobs/app@" + observedDigest},
		{name: "mounted blob", method: http.MethodPost, url: "https://reg.example.com/v2/team/app/blobs/uploads/?from=team%2Fbase&mount=" + observedDigest, status: http.StatusCreated, want: "reg.example.com/team/app@" + observedDigest},
		{name: "redirect of a blob HEAD", method: http.MethodHead, url: "https://reg.example.com/v2/team/app/blobs/" + observedDigest, status: http.StatusTemporaryRedirect},
		{name: "HEAD outside the registry API", method: http.MethodHead, url: "https://storage.example.com/bucket/" + observedDigest, status: http.StatusOK},
		{name: "missing blob", method: http.MethodHead, url: "https://reg.example.com/v2/team/app/blobs/" + observedDigest, status: http.StatusNotFound},
		{name: "mount refused", method: http.MethodPost, url: "https://reg.example.com/v2/team/app/blobs/uploads/?from=team%2Fbase&mount=" + observedDigest, status: http.StatusAccepted},
		{name: "upload started", method: http.MethodPost, url: "https://reg.example.com/v2/team/app/blobs/uploads/", status: http.StatusAccepted},
		{name: "upload committed", method: http.MethodPut, url: "https://reg.example.com/v2/team/app/blobs/uploads/123?digest=" + observedDigest, status: http.StatusCreated, commit: "reg.example.com/team/app@" + observedDigest},
		{name: "failed commit", method: http.MethodPut, url: "https://reg.example.com/v2/team/app/blobs/uploads/123?digest=" + observedDigest, status: http.StatusBadRequest},
		{name: "child manifest", method: http.MethodHead, url: "https://reg.example.com/v2/team/app/manifests/" + observedDigest, status: http.StatusOK, header: observedDigest, manifest: "reg.example.com/team/app@" + observedDigest},
		{name: "different manifest", method: http.MethodHead, url: "https://reg.example.com/v2/team/app/manifests/" + observedDigest, status: http.StatusOK, header: "sha256:other"},
		{name: "existing manifest", method: http.MethodHead, url: "https://reg.example.com/v2/team/app/manifests/latest", status: http.StatusOK, header: observedDigest},
		{name: "upload session status", method: http.MethodHead, url: "https://reg.example.com/v2/team/app/blobs/uploads/123", status: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			observer := &recordingObserver{}
			rt := wrapBlobObserver(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: tc.status, Header: http.Header{"Docker-Content-Digest": {tc.header}}, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
			}))
			req, err := http.NewRequestWithContext(WithBlobObserver(context.Background(), observer), tc.method, tc.url, nil)
			if err != nil {
				t.Fatalf("creating request: %v", err)
			}
			resp, err := rt.RoundTrip(req)
			if err != nil {
				t.Fatalf("RoundTrip() returned error: %v", err)
			}
			resp.Body.Close()
			if got := strings.Join(observer.committed, ","); got != tc.commit {
				t.Errorf("committed %q, want %q", got, tc.commit)
			}
			if got := strings.Join(observer.manifests, ","); got != tc.manifest {
				t.Errorf("manifests %q, want %q", got, tc.manifest)
			}
			if got := strings.Join(observer.present, ","); got != tc.want {
				t.Errorf("present %q, want %q", got, tc.want)
			}
		})
	}
}

// TestBlobObserverFollowsRedirectedHEADs covers a registry that redirects a
// blob HEAD to object storage: the 200 of the last hop counts for the blob
// the registry request asked about.
func TestBlobObserverFollowsRedirectedHEADs(t *testing.T) {
	observer := &recordingObserver{}
	ctx := WithBlobObserver(context.Background(), observer)
	rt := wrapBlobObserver(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == "reg.example.com" {
			return &http.Response{StatusCode: http.StatusTemporaryRedirect, Header: http.Header{"Location": {"https://cdn.example.com/blob?sig=x"}}, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
	}))
	client := &http.Client{Transport: rt}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, "https://reg.example.com/v2/team/app/blobs/"+observedDigest, nil)
	if err != nil {
		t.Fatalf("creating request: %v", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Do() returned error: %v", err)
	}
	resp.Body.Close()
	if want := "reg.example.com/team/app@" + observedDigest; len(observer.present) != 1 || observer.present[0] != want {
		t.Errorf("reported %q, want [%q]", observer.present, want)
	}
}

// TestBlobObserverFollowsRedirectedMounts covers a mount request that the
// registry redirects before it succeeds, and an ordinary upload request that
// does the same and must not be taken for a mount.
func TestBlobObserverFollowsRedirectedMounts(t *testing.T) {
	for _, tc := range []struct {
		name string
		url  string
		want []string
	}{
		{name: "mount", url: "https://reg.example.com/v2/team/app/blobs/uploads/?from=team%2Fbase&mount=" + observedDigest, want: []string{"reg.example.com/team/app@" + observedDigest}},
		{name: "upload", url: "https://reg.example.com/v2/team/app/blobs/uploads/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			observer := &recordingObserver{}
			rt := wrapBlobObserver(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.URL.Path != "/v2/team/app/blobs/uploads/redirected" {
					return &http.Response{StatusCode: http.StatusTemporaryRedirect, Header: http.Header{"Location": {"/v2/team/app/blobs/uploads/redirected"}}, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
				}
				return &http.Response{StatusCode: http.StatusCreated, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
			}))
			req, err := http.NewRequestWithContext(WithBlobObserver(context.Background(), observer), http.MethodPost, tc.url, nil)
			if err != nil {
				t.Fatalf("creating request: %v", err)
			}
			resp, err := (&http.Client{Transport: rt}).Do(req)
			if err != nil {
				t.Fatalf("Do() returned error: %v", err)
			}
			resp.Body.Close()
			if strings.Join(observer.present, ",") != strings.Join(tc.want, ",") {
				t.Errorf("reported %q, want %q", observer.present, tc.want)
			}
		})
	}
}

// TestBlobObserverIsInstalledWhereTransportsEnterGoCR makes sure every
// transport installed with WithTransport reports to the observer, and that
// requests without one are left alone.
func TestBlobObserverIsInstalledWhereTransportsEnterGoCR(t *testing.T) {
	rt := wrapEntry(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
	}))
	url := "https://reg.example.com/v2/team/app/blobs/" + observedDigest

	req, _ := http.NewRequest(http.MethodHead, url, nil)
	if _, err := rt.RoundTrip(req); err != nil {
		t.Fatalf("RoundTrip() without an observer returned error: %v", err)
	}

	observer := &recordingObserver{}
	req, _ = http.NewRequestWithContext(WithBlobObserver(context.Background(), observer), http.MethodHead, url, nil)
	if _, err := rt.RoundTrip(req); err != nil {
		t.Fatalf("RoundTrip() returned error: %v", err)
	}
	if len(observer.present) != 1 {
		t.Errorf("reported %q, want the existing blob", observer.present)
	}
}
