package registryopts

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

type recordingObserver struct {
	present []string
}

func (o *recordingObserver) BlobPresent(repository, digest string) {
	o.present = append(o.present, repository+"@"+digest)
}

const observedDigest = "sha256:1110d13720997cdb8a454b0b27ac6454ecf35d8896bed0de38b31fb66954fd90"

// TestBlobObserverReportsBlobsThatNeedNoUpload covers what the registry
// transport reports to the observer in a request's context: a blob that exists
// and one that was mounted, but no other request.
func TestBlobObserverReportsBlobsThatNeedNoUpload(t *testing.T) {
	for _, tc := range []struct {
		name   string
		method string
		url    string
		status int
		want   string
	}{
		{name: "existing blob", method: http.MethodHead, url: "https://reg.example.com/v2/team/app/blobs/" + observedDigest, status: http.StatusOK, want: "team/app@" + observedDigest},
		{name: "repository named blobs", method: http.MethodHead, url: "https://reg.example.com/v2/team/blobs/app/blobs/" + observedDigest, status: http.StatusOK, want: "team/blobs/app@" + observedDigest},
		{name: "mounted blob", method: http.MethodPost, url: "https://reg.example.com/v2/team/app/blobs/uploads/?from=team%2Fbase&mount=" + observedDigest, status: http.StatusCreated, want: "team/app@" + observedDigest},
		{name: "missing blob", method: http.MethodHead, url: "https://reg.example.com/v2/team/app/blobs/" + observedDigest, status: http.StatusNotFound},
		{name: "mount refused", method: http.MethodPost, url: "https://reg.example.com/v2/team/app/blobs/uploads/?from=team%2Fbase&mount=" + observedDigest, status: http.StatusAccepted},
		{name: "upload started", method: http.MethodPost, url: "https://reg.example.com/v2/team/app/blobs/uploads/", status: http.StatusAccepted},
		{name: "upload committed", method: http.MethodPut, url: "https://reg.example.com/v2/team/app/blobs/uploads/123?digest=" + observedDigest, status: http.StatusCreated},
		{name: "existing manifest", method: http.MethodHead, url: "https://reg.example.com/v2/team/app/manifests/latest", status: http.StatusOK},
		{name: "upload session status", method: http.MethodHead, url: "https://reg.example.com/v2/team/app/blobs/uploads/123", status: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			observer := &recordingObserver{}
			rt := wrapBlobObserver(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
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
			var want []string
			if tc.want != "" {
				want = []string{tc.want}
			}
			if strings.Join(observer.present, ",") != strings.Join(want, ",") {
				t.Errorf("reported %q, want %q", observer.present, want)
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
