package deploy

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/bazel-contrib/rules_img/img_tool/pkg/api"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/deployvfs"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/progress"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/push"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/registryopts"
)

func TestExtractProgressFlag(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{name: "absent", args: []string{"--request-file", "req.json"}, want: ""},
		{name: "joined", args: []string{"--progress=log", "--jobs=4"}, want: "log"},
		{name: "separate", args: []string{"--progress", "none"}, want: "none"},
		{name: "missing value", args: []string{"--jobs=4", "--progress"}, want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := extractProgressFlag(tc.args); got != tc.want {
				t.Errorf("extractProgressFlag(%q) = %q, want %q", tc.args, got, tc.want)
			}
		})
	}
}

func TestApplyProgressMode(t *testing.T) {
	// Auto-detection depends on the environment, so only explicit values are
	// asserted here (see the progress package for the auto-detection tests).
	for _, tc := range []struct {
		name             string
		value            string
		persistentWorker bool
		want             progress.Mode
	}{
		{name: "bar", value: "bar", want: progress.ModeBar},
		{name: "log", value: "log", want: progress.ModeLog},
		{name: "none", value: "none", want: progress.ModeNone},
		{
			// Bars can't work when requests are multiplexed onto one stderr.
			name:             "bar degrades to log in the worker",
			value:            "bar",
			persistentWorker: true,
			want:             progress.ModeLog,
		},
		{
			name:             "none is honored in the worker",
			value:            "none",
			persistentWorker: true,
			want:             progress.ModeNone,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := applyProgressMode(tc.value, tc.persistentWorker); err != nil {
				t.Fatalf("applyProgressMode(%q, %v) returned error: %v", tc.value, tc.persistentWorker, err)
			}
			if got := progress.CurrentMode(); got != tc.want {
				t.Errorf("progress mode = %v, want %v", got, tc.want)
			}
		})
	}

	if err := applyProgressMode("bogus", false); err == nil {
		t.Error("applyProgressMode(\"bogus\", false) = nil error, want an error")
	}
}

// TestInteractivePushShowsAByteBarPerImage pushes images from a real deploy VFS
// through the real registry transport with progress bars on, and checks that
// the row of every image fills its byte bar by the time its manifest is put:
// from the bytes read for the uploads on a first push, and from the registry
// answering that it has the blobs already on a second one.
func TestInteractivePushShowsAByteBarPerImage(t *testing.T) {
	out := captureBars(t)
	reg := newNaiveRegistry()
	layoutDirs, dm, images := buildSharedLayerLayouts(t, "reg.example.com", 2, 1)
	// Redraw the live region as each manifest is put: by then, every blob of the
	// image must have been accounted for.
	inner := reg.transport()
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodPut && strings.Contains(req.URL.Path, "/manifests/") {
			progress.Flush()
		}
		return inner.RoundTrip(req)
	})

	pushWithBars(t, transport, layoutDirs, dm)
	blobPuts, _, _ := reg.snapshot()
	if len(blobPuts) == 0 {
		t.Fatal("the first push uploaded no blobs")
	}
	for _, repository := range images.repositories {
		assertFullRow(t, out.String(), "reg.example.com/"+repository+":latest")
	}

	// The same images under another tag: the manifests are new, the blobs are
	// all there already.
	out.Reset()
	pushWithBars(t, transport, layoutDirs, dm, "v2")
	if again, _, _ := reg.snapshot(); len(again) != len(blobPuts) {
		t.Fatalf("the second push uploaded blobs again: %d blob puts, want %d", len(again), len(blobPuts))
	}
	for _, repository := range images.repositories {
		assertFullRow(t, out.String(), "reg.example.com/"+repository+":v2")
	}
}

// A new index can reference an image that was already pushed. Its successful
// manifest HEAD skips all the blob checks and uploads for that image.
func TestInteractiveIndexCreditsExistingChild(t *testing.T) {
	out := captureBars(t)
	reg := newNaiveRegistry()
	dirs, dm, images := buildSharedLayerLayouts(t, "reg.example.com", 1, 1)
	inner := reg.transport()
	pushWithBars(t, inner, dirs, dm)
	out.Reset()

	ops, err := dm.PushOperations()
	if err != nil {
		t.Fatal(err)
	}
	op := ops[0].PushDeployOperation
	index, err := json.Marshal(map[string]any{
		"schemaVersion": 2,
		"mediaType":     types.OCIImageIndex,
		"manifests":     []api.Descriptor{op.Root},
	})
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256Hash(index)
	if err := os.WriteFile(filepath.Join(dirs[0], "blobs", "sha256", hash.Hex), index, 0644); err != nil {
		t.Fatal(err)
	}
	op.RootKind = "index"
	op.Root = api.Descriptor{Digest: hash.String(), MediaType: string(types.OCIImageIndex), Size: int64(len(index))}
	op.Tags = []string{"index"}
	dm.Operations[0], err = json.Marshal(op)
	if err != nil {
		t.Fatal(err)
	}
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if strings.Contains(req.URL.Path, "/blobs/") {
			t.Errorf("unexpected request for an existing child's blob: %s", req.URL.Path)
		}
		if req.Method == http.MethodPut && strings.HasSuffix(req.URL.Path, "/manifests/index") {
			progress.Flush()
		}
		return inner.RoundTrip(req)
	})
	pushWithBars(t, transport, dirs, dm)
	assertFullRow(t, out.String(), "reg.example.com/"+images.repositories[0]+":index")
}

// pushWithBars pushes the operations of dm the way DeployWithExtras does,
// without the deduplicated push.
func pushWithBars(t *testing.T, transport http.RoundTripper, layoutDirs []string, dm api.DeployManifest, extraTags ...string) {
	t.Helper()
	vfsBuilder := deployvfs.NewBuilder(dm)
	for _, layoutDir := range layoutDirs {
		vfsBuilder = vfsBuilder.WithOCILayout(layoutDir)
	}
	vfs, err := vfsBuilder.Build()
	if err != nil {
		t.Fatalf("building VFS: %v", err)
	}
	ops, err := dm.PushOperations()
	if err != nil {
		t.Fatalf("reading push operations: %v", err)
	}
	builder := push.NewBuilder(vfs).
		WithJobs(4).
		WithRemoteOptions(registryopts.Default().WithTransport(transport).Remote()...)
	if len(extraTags) > 0 {
		builder = builder.WithExtraTags(extraTags)
	}
	if _, err := builder.Build().PushAll(context.Background(), ops, "eager"); err != nil {
		t.Fatalf("PushAll() returned error: %v", err)
	}
}

// assertFullRow checks that some frame drawn in out has a row for label whose
// byte bar is as full as the bar of a running row gets: all but its last cell.
func assertFullRow(t *testing.T, out, label string) {
	t.Helper()
	for _, line := range strings.Split(stripEscapes(out), "\n") {
		if strings.HasPrefix(line, label+" ") && strings.Contains(line, "█████████░") {
			return
		}
	}
	t.Errorf("no frame shows a full byte bar for %s:\n%s", label, stripEscapes(out))
}

// stripEscapes removes the ANSI escape sequences from s.
var escapeSequence = regexp.MustCompile(`\x1b(\[[0-9;?]*[A-Za-z]|\][^\x1b]*\x1b\\)`)

func stripEscapes(s string) string {
	return escapeSequence.ReplaceAllString(s, "")
}

// captureBars switches to progress bars for the duration of the test, drawn on
// a wide terminal into a file that stands in for stderr.
func captureBars(t *testing.T) *barCapture {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatalf("creating stderr capture file: %v", err)
	}
	previousStderr := os.Stderr
	previousMode := progress.CurrentMode()
	t.Cleanup(func() {
		os.Stderr = previousStderr
		progress.SetMode(previousMode)
		file.Close()
	})
	t.Setenv("COLUMNS", "160")
	os.Stderr = file
	progress.SetMode(progress.ModeBar)
	return &barCapture{t: t, file: file}
}

type barCapture struct {
	t    *testing.T
	file *os.File
}

func (c *barCapture) String() string {
	c.t.Helper()
	data, err := os.ReadFile(c.file.Name())
	if err != nil {
		c.t.Fatalf("reading stderr capture: %v", err)
	}
	return string(data)
}

func (c *barCapture) Reset() {
	c.t.Helper()
	if err := c.file.Truncate(0); err != nil {
		c.t.Fatalf("truncating stderr capture: %v", err)
	}
	if _, err := c.file.Seek(0, io.SeekStart); err != nil {
		c.t.Fatalf("rewinding stderr capture: %v", err)
	}
}
