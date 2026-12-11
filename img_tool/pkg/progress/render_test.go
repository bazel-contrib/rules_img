package progress

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
)

// testClock is a clock the test advances by hand.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// syncBuffer is a bytes.Buffer safe for the renderer goroutine to write to.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// startTestSession switches to ModeBar and installs an explicit session (as
// Begin would) that draws into a buffer on a terminal of the given size, with a
// clock the test controls.
func startTestSession(t *testing.T, title string, columns, rows int) (*session, *syncBuffer, *testClock) {
	t.Helper()
	restoreMode(t)
	restoreLogs(t)
	SetMode(ModeBar)

	out := &syncBuffer{}
	clock := &testClock{now: time.Unix(1_700_000_000, 0)}
	s := &session{
		out:      out,
		title:    title,
		explicit: true,
		now:      clock.Now,
		size:     func() (int, int) { return columns, rows },
		started:  clock.Now(),
	}
	sessionMu.Lock()
	if current != nil {
		sessionMu.Unlock()
		t.Fatal("a live region is already in use")
	}
	current = s
	sessionMu.Unlock()
	t.Cleanup(func() {
		sessionMu.Lock()
		defer sessionMu.Unlock()
		if current == s {
			current = nil
		}
	})
	return s, out, clock
}

// render returns the frame the session would draw now, without escape codes.
func render(s *session) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var lines []string
	for _, line := range s.frame() {
		lines = append(lines, stripANSI(line))
	}
	return lines
}

func stripANSI(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] == '\x1b' {
			i = skipEscape(s, i)
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

func TestFrameShowsHeaderAndRunningRows(t *testing.T) {
	s, _, clock := startTestSession(t, "deploy", 140, 40)
	ctx, stop := InitProgress(context.Background(), "pushed")
	defer stop()

	api := NewTask(ctx, "ghcr.io/acme/api:latest", "image")
	worker := NewTask(ctx, "ghcr.io/acme/worker:latest", "image")
	NewTask(ctx, "ghcr.io/acme/cron:latest", "image") // stays queued
	api.SetArtifact("4f1a9c0b2e7d")
	api.Start("")
	worker.Start("pushing")
	clock.Advance(1500 * time.Millisecond)
	worker.Done(nil)

	lines := render(s)
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want the header and one running row:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	header := lines[0]
	for _, want := range []string{"img deploy", "1/3", "1 queued", "1.5s"} {
		if !strings.Contains(header, want) {
			t.Errorf("header %q does not contain %q", header, want)
		}
	}
	row := lines[1]
	// A task started without a message shows the batch's: "pushed" -> "pushing".
	for _, want := range []string{"ghcr.io/acme/api:latest", "pushing", "4f1a9c0b2e7d", "1.5s"} {
		if !strings.Contains(row, want) {
			t.Errorf("row %q does not contain %q", row, want)
		}
	}
	if !strings.ContainsAny(row, strings.Join(spinnerFrames, "")) {
		t.Errorf("row %q has no spinner", row)
	}
	for i, line := range lines {
		if got := visibleWidth(line); got > 139 {
			t.Errorf("line %d is %d cells wide, want at most 139 on a 140-column terminal", i, got)
		}
	}
}

func TestBlobRowsShowBytesAndFinishWhenWritten(t *testing.T) {
	s, _, clock := startTestSession(t, "deploy", 140, 40)
	ctx, stop := InitProgress(context.Background(), "loaded")
	defer stop()

	digest := "sha256:1110d13720997cdb8a454b0b27ac6454ecf35d8896bed0de38b31fb66954fd90"
	w, err := Writer(ctx, 4_000_000, digest)
	if err != nil {
		t.Fatalf("Writer() returned error: %v", err)
	}
	clock.Advance(time.Second)
	if _, err := w.Write(make([]byte, 1_000_000)); err != nil {
		t.Fatalf("Write() returned error: %v", err)
	}

	lines := render(s)
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want the header and the blob's row:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	for _, want := range []string{"1110d1372099", "loading", "1.0/4.0 MB", "1.0 MB/s", "██░░░░░░░░"} {
		if !strings.Contains(lines[1], want) {
			t.Errorf("row %q does not contain %q", lines[1], want)
		}
	}
	if !strings.Contains(lines[0], "1.0/4.0 MB") {
		t.Errorf("header %q does not carry the bytes", lines[0])
	}

	if _, err := w.Write(make([]byte, 3_000_000)); err != nil {
		t.Fatalf("Write() returned error: %v", err)
	}
	lines = render(s)
	if len(lines) != 1 {
		t.Errorf("a finished blob still has a row:\n%s", strings.Join(lines, "\n"))
	}
	if !strings.Contains(lines[0], "1/1") {
		t.Errorf("header %q does not count the finished blob", lines[0])
	}
}

func TestHeaderBarStaysShortOfFullUntilEverythingFinished(t *testing.T) {
	s, _, _ := startTestSession(t, "deploy", 100, 40)
	ctx, stop := InitProgress(context.Background(), "pushed")
	defer stop()

	src := newSource(ctx)
	src.set(100, 100)
	task := NewTask(ctx, "ghcr.io/acme/api:latest", "image")
	task.Start("pushing")

	header := render(s)[0]
	if !strings.Contains(header, "░") {
		t.Errorf("header %q shows a full bar while an image is still being pushed", header)
	}
	task.Done(nil)
	src.done.Store(true)
	header = render(s)[0]
	if strings.Contains(header, "░") {
		t.Errorf("header %q is not full once everything finished", header)
	}
}

func TestHeaderBarNeverShrinks(t *testing.T) {
	s, _, _ := startTestSession(t, "deploy", 100, 40)
	ctx, stop := InitProgress(context.Background(), "pushed")
	defer stop()

	// go-containerregistry only adds a blob's size to the total once it starts
	// on it, so the fraction drops whenever another upload starts.
	src := newSource(ctx)
	src.set(100, 50)
	before := strings.Count(render(s)[0], "█")
	src.set(1000, 50)
	after := strings.Count(render(s)[0], "█")
	if after < before {
		t.Errorf("header bar shrank from %d to %d cells", before, after)
	}
}

func TestNarrowTerminalDropsCellsInsteadOfWrapping(t *testing.T) {
	s, _, clock := startTestSession(t, "deploy", 50, 40)
	ctx, stop := InitProgress(context.Background(), "loaded")
	defer stop()

	w, err := Writer(ctx, 4_000_000, "sha256:1110d13720997cdb8a454b0b27ac6454ecf35d8896bed0de38b31fb66954fd90")
	if err != nil {
		t.Fatalf("Writer() returned error: %v", err)
	}
	clock.Advance(time.Second)
	_, _ = w.Write(make([]byte, 1_000_000))
	task := NewTask(ctx, "registry.example.com/a/very/long/repository/name:with-a-tag", "image")
	task.Start("pushing")

	lines := render(s)
	for i, line := range lines {
		if got := visibleWidth(line); got > 49 {
			t.Errorf("line %d %q is %d cells wide, want at most 49 on a 50-column terminal", i, line, got)
		}
	}
	// The label is cut at its start, so the tag stays visible.
	if !strings.Contains(strings.Join(lines, "\n"), "with-a-tag") {
		t.Errorf("long label lost its tag:\n%s", strings.Join(lines, "\n"))
	}
}

func TestFrameFitsTheScreen(t *testing.T) {
	s, _, _ := startTestSession(t, "deploy", 100, 6)
	ctx, stop := InitProgress(context.Background(), "pushed")
	defer stop()
	for i := range 10 {
		NewTask(ctx, fmt.Sprintf("ghcr.io/acme/image-%d:latest", i), "image").Start("pushing")
	}

	lines := render(s)
	if len(lines) > 5 {
		t.Fatalf("got %d lines on a 6-row terminal:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	if last := lines[len(lines)-1]; !strings.Contains(last, "… and 7 more") {
		t.Errorf("last line = %q, want it to say how many rows are hidden", last)
	}
}

func TestFailurePrintsALineAndSummaryCountsOutcomes(t *testing.T) {
	_, out, _ := startTestSession(t, "deploy", 120, 40)
	ctx, stop := InitProgress(context.Background(), "pushed")

	ok := NewTask(ctx, "ghcr.io/acme/api:latest", "image")
	ok.Start("pushing")
	ok.Done(nil)
	bad := NewTask(ctx, "ghcr.io/acme/worker:latest", "image")
	bad.Start("pushing")
	bad.Done(errors.New("PUT manifest: 403 Forbidden\nmore details"))
	canceled := NewTask(ctx, "ghcr.io/acme/cron:latest", "image")
	canceled.Start("pushing")
	canceled.Done(context.Canceled)
	NewTask(ctx, "ghcr.io/acme/never:latest", "image") // never started
	if err := CompletedWriter(ctx, 10, "sha256:cafe"); err != nil {
		t.Fatalf("CompletedWriter() returned error: %v", err)
	}
	stop()

	got := stripANSI(out.String())
	if !strings.Contains(got, "✗ ghcr.io/acme/worker:latest") || !strings.Contains(got, "failed: PUT manifest: 403 Forbidden") {
		t.Errorf("output does not report the failure:\n%s", got)
	}
	if strings.Contains(got, "more details") {
		t.Errorf("failure line is not limited to the first line of the error:\n%s", got)
	}
	if strings.Contains(got, "cron") && strings.Contains(got, "✗ ghcr.io/acme/cron") {
		t.Errorf("a canceled task was reported as failed:\n%s", got)
	}

	sessionMu.Lock()
	s := current
	sessionMu.Unlock()
	s.mu.Lock()
	summary := stripANSI(s.summary(nil))
	s.mu.Unlock()
	if want := "✗ pushed 1 image · 1 blob already present · 1 failed in "; !strings.HasPrefix(summary, want) {
		t.Errorf("summary = %q, want it to start with %q", summary, want)
	}
}

// captureOutput makes new live regions draw into the returned buffer.
func captureOutput(t *testing.T) *syncBuffer {
	t.Helper()
	out := &syncBuffer{}
	previous := output
	output = out
	t.Cleanup(func() { output = previous })
	return out
}

func TestBeginLeavesOneSummaryForAllBatches(t *testing.T) {
	restoreMode(t)
	restoreLogs(t)
	SetMode(ModeBar)
	out := captureOutput(t)
	end := Begin("deploy")
	sessionMu.Lock()
	s := current
	sessionMu.Unlock()
	if s == nil {
		t.Fatal("Begin() did not start a live region")
	}
	s.mu.Lock()
	s.osc = false
	s.size = func() (int, int) { return 100, 40 }
	s.mu.Unlock()

	// Overlapping batches, then one after them: all in the same region.
	pushCtx, stopPush := InitProgress(context.Background(), "pushed")
	loadCtx, stopLoad := InitProgress(context.Background(), "loaded")
	NewTask(pushCtx, "ghcr.io/acme/api:latest", "image").Done(nil)
	w, _ := Writer(loadCtx, 2, "sha256:beef")
	_, _ = w.Write([]byte("ab"))
	stopLoad()
	stopPush()
	uploadCtx, stopUpload := InitProgress(context.Background(), "uploaded")
	NewTask(uploadCtx, "cafe", "blob").Done(nil)
	stopUpload()

	if got := stripANSI(out.String()); strings.Contains(got, "✓") {
		t.Errorf("summary printed before the end of the session:\n%s", got)
	}
	end(nil)
	sessionMu.Lock()
	inUse := current != nil
	sessionMu.Unlock()
	if inUse {
		t.Error("the live region is still in use after Begin's end function")
	}
	got := stripANSI(out.String())
	if want := "✓ pushed 1 image · loaded 1 blob · uploaded 1 blob in "; !strings.Contains(got, want) {
		t.Errorf("output does not end with the summary %q:\n%s", want, got)
	}
	if strings.Count(got, "✓") != 1 {
		t.Errorf("want exactly one summary line:\n%s", got)
	}
}

func TestImplicitSessionEndsWithItsBatch(t *testing.T) {
	restoreMode(t)
	restoreLogs(t)
	SetMode(ModeBar)
	out := captureOutput(t)
	ctx, stop := InitProgress(context.Background(), "loaded")
	if b, _ := batchFromContext(ctx); b == nil {
		t.Fatal("InitProgress() did not attach a batch")
	}
	if err := CompletedWriter(ctx, 2, "sha256:beef"); err != nil {
		t.Fatalf("CompletedWriter() returned error: %v", err)
	}
	stop()

	sessionMu.Lock()
	inUse := current != nil
	sessionMu.Unlock()
	if inUse {
		t.Error("the implicit live region is still in use after its only batch stopped")
	}
	if got := stripANSI(out.String()); !strings.Contains(got, "✓ 1 blob already present in ") {
		t.Errorf("output does not end with the summary:\n%s", got)
	}
}

func TestPaintErasesThePreviousFrame(t *testing.T) {
	s, out, _ := startTestSession(t, "deploy", 100, 40)
	s.mu.Lock()
	s.paint(nil, []string{"a", "b", "c"})
	s.paint([]string{"above"}, []string{"d"})
	s.mu.Unlock()

	got := out.String()
	// The second paint goes back up the three rows of the first frame, prints
	// the line above and the new one-row frame, and erases the row left over.
	want := beginSynchronizedUpdate +
		"\x1b[2Ka\n\x1b[2Kb\n\x1b[2Kc\n" +
		endSynchronizedUpdate +
		beginSynchronizedUpdate +
		"\r\x1b[3A" +
		"\x1b[2Kabove\n\x1b[2Kd\n" +
		"\x1b[2K\n\x1b[1A" +
		endSynchronizedUpdate
	if got != want {
		t.Errorf("paint wrote\n%q\nwant\n%q", got, want)
	}
}

func TestFormatting(t *testing.T) {
	for _, tc := range []struct {
		got, want string
	}{
		{formatBytes(999), "999 B"},
		{formatBytes(12_345), "12 kB"},
		{formatBytes(42_100_000), "42.1 MB"},
		{formatBytes(3_200_000_000), "3.2 GB"},
		{formatTransfer(42_100_000, 78_300_000), "42.1/78.3 MB"},
		{formatTransfer(500, 4_000), "0.5/4.0 kB"},
		{formatTransfer(1_500, 1_500), "1.5/1.5 kB"},
		{formatTransfer(1_400, 1_400), "1.4/1.4 kB"},
		{formatTransfer(12_000, 12_000), "12/12 kB"},
		{formatTransfer(266, 266), "266/266 B"},
		{formatTransfer(1234, 0), "1 kB"},
		{formatElapsed(250 * time.Millisecond), "250ms"},
		{formatElapsed(3400 * time.Millisecond), "3.4s"},
		{truncate("abcdef", 4), "abc…"},
		{truncate("abc", 4), "abc"},
		{truncateLeft("ghcr.io/acme/api:latest", 12), "…/api:latest"},
		{presentTense("pushed"), "pushing"},
		{presentTense("loaded"), "loading"},
		{presentTense("staged"), "staging"},
		{presentTense("uploaded"), "uploading"},
	} {
		if tc.got != tc.want {
			t.Errorf("got %q, want %q", tc.got, tc.want)
		}
	}
	if got := visibleWidth(cyan("██") + dim("░░")); got != 4 {
		t.Errorf("visibleWidth of a colored bar = %d, want 4", got)
	}
	if got := filledCells(0.999, 24, false); got != 23 {
		t.Errorf("filledCells(0.999, 24, unfinished) = %d, want 23", got)
	}
	if got := filledCells(1, 24, true); got != 24 {
		t.Errorf("filledCells(1, 24, done) = %d, want 24", got)
	}
}

func TestTrackBlobsPacesARowByItsBlobs(t *testing.T) {
	s, _, clock := startTestSession(t, "deploy", 160, 40)
	ctx, stop := InitProgress(context.Background(), "pushed")
	defer stop()

	blobs := NewBlobs()
	// Two images in one repository share the base layer; the second also has a
	// layer the registry already has.
	api := NewTask(ctx, "ghcr.io/acme/api:latest", "image")
	api.TrackBlobs(blobs, "acme/api", []string{"sha256:base", "sha256:api", "sha256:base"}, []int64{3_000_000, 1_000_000, 3_000_000})
	worker := NewTask(ctx, "ghcr.io/acme/api:worker", "image")
	worker.TrackBlobs(blobs, "acme/api", []string{"sha256:base", "sha256:cached"}, []int64{3_000_000, 4_000_000})
	api.Start("pushing")
	worker.Start("pushing")

	clock.Advance(time.Second)
	read := blobs.ReadObserver("acme/api")("sha256:base")
	read(1_500_000)
	blobs.BlobPresent("acme/api", "sha256:cached")
	// The same digest in another repository is another upload.
	blobs.ReadObserver("acme/other")("sha256:api")(1_000_000)

	lines := render(s)
	if len(lines) != 3 {
		t.Fatalf("got %d lines, want the header and two rows:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	// A blob listed twice counts once: 1.5 of 4.0 MB.
	for _, want := range []string{"1.5/4.0 MB · 1.5 MB/s", "███░░░░░░░"} {
		if !strings.Contains(lines[1], want) {
			t.Errorf("api row %q does not contain %q", lines[1], want)
		}
	}
	// The blob the registry has is complete, but moved no bytes.
	for _, want := range []string{"5.5/7.0 MB · 1.5 MB/s", "███████░░░"} {
		if !strings.Contains(lines[2], want) {
			t.Errorf("worker row %q does not contain %q", lines[2], want)
		}
	}

	// A retried upload reads the blob again from the start.
	blobs.ReadObserver("acme/api")("sha256:base")(500_000)
	if row := render(s)[1]; !strings.Contains(row, "0.5/4.0 MB") {
		t.Errorf("api row %q does not start the retried blob over", row)
	}
}

func TestHeaderCountsAPushersBytesOnce(t *testing.T) {
	s, _, _ := startTestSession(t, "deploy", 160, 40)
	ctx, updates, finish := TrackTransfers(context.Background(), "pushed", "pushing")
	defer finish(nil)

	blobs := NewBlobs()
	for _, tag := range []string{"latest", "v1"} {
		task := NewTask(ctx, "ghcr.io/acme/api:"+tag, "image")
		task.TrackBlobs(blobs, "acme/api", []string{"sha256:base"}, []int64{2_000_000})
		task.Start("pushing")
	}
	blobs.ReadObserver("acme/api")("sha256:base")(1_000_000)
	// go-containerregistry uploads the shared blob once, and says so.
	updates <- v1.Update{Total: 2_000_000, Complete: 1_000_000}
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(render(s)[0], "1.0/2.0 MB") {
		if time.Now().After(deadline) {
			t.Fatalf("header %q does not carry the pusher's bytes, once", render(s)[0])
		}
		time.Sleep(time.Millisecond)
	}
}

func TestHeaderRateCountsOnlyBytesMoved(t *testing.T) {
	s, _, clock := startTestSession(t, "deploy", 160, 40)
	ctx, updates, finish := TrackTransfers(context.Background(), "pushed", "pushing")
	defer finish(nil)

	blobs := NewBlobs()
	task := NewTask(ctx, "ghcr.io/acme/api:latest", "image")
	task.TrackBlobs(blobs, "ghcr.io/acme/api", []string{"sha256:cached", "sha256:new"}, []int64{10_000_000, 2_000_000})
	task.Start("pushing")
	clock.Advance(time.Second)
	// go-containerregistry credits the cached blob's full size, as if moved.
	blobs.BlobPresent("ghcr.io/acme/api", "sha256:cached")
	blobs.ReadObserver("ghcr.io/acme/api")("sha256:new")(1_000_000)
	updates <- v1.Update{Total: 12_000_000, Complete: 11_000_000}

	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(render(s)[0], "11.0/12.0 MB") {
		if time.Now().After(deadline) {
			t.Fatalf("header %q does not carry the pusher's bytes", render(s)[0])
		}
		time.Sleep(time.Millisecond)
	}
	if header := render(s)[0]; !strings.Contains(header, "· 1.0 MB/s ·") {
		t.Errorf("header %q does not show the rate of the bytes moved alone", header)
	}

	// A retried upload takes back the bytes of its failed attempt.
	blobs.ReadObserver("ghcr.io/acme/api")("sha256:new")(500_000)
	if header := render(s)[0]; !strings.Contains(header, "· 500 kB/s ·") {
		t.Errorf("header %q still counts the bytes of a retried attempt", header)
	}
}

func TestUnfinishedTransfersAreNotCountedAsDone(t *testing.T) {
	s, _, _ := startTestSession(t, "deploy", 120, 40)
	ctx, stop := InitProgress(context.Background(), "loaded")

	done, _ := Writer(ctx, 2, "sha256:done")
	_, _ = done.Write([]byte("ab"))
	partial, _ := Writer(ctx, 4, "sha256:partial")
	_, _ = partial.Write([]byte("ab")) // the copy failed half way
	stop()

	s.mu.Lock()
	summary := stripANSI(s.summary(errors.New("copying data to writer: broken pipe")))
	s.mu.Unlock()
	if want := "✗ loaded 1 blob in "; !strings.HasPrefix(summary, want) {
		t.Errorf("summary = %q, want it to start with %q", summary, want)
	}
}

func TestPendingTransferFinishesOnceCommitted(t *testing.T) {
	s, _, _ := startTestSession(t, "deploy", 120, 40)
	ctx, stop := InitProgress(context.Background(), "loaded")

	committed, err := PendingWriter(ctx, 2, "sha256:committed")
	if err != nil {
		t.Fatalf("PendingWriter() returned error: %v", err)
	}
	_, _ = committed.Write([]byte("ab"))
	rejected, _ := PendingWriter(ctx, 2, "sha256:rejected")
	_, _ = rejected.Write([]byte("ab"))
	if lines := render(s); len(lines) != 3 {
		t.Fatalf("transfers awaiting their commit left the region:\n%s", strings.Join(lines, "\n"))
	}
	Transferred(ctx, "sha256:committed")
	if lines := render(s); len(lines) != 2 || strings.Contains(lines[1], "committed") {
		t.Errorf("a committed transfer kept its row:\n%s", strings.Join(lines, "\n"))
	}
	// The content store rejects the other one: it is never reported transferred.
	stop()

	s.mu.Lock()
	summary := stripANSI(s.summary(nil))
	s.mu.Unlock()
	if want := "✓ loaded 1 blob in "; !strings.HasPrefix(summary, want) {
		t.Errorf("summary = %q, want it to start with %q", summary, want)
	}
}

func TestTrackBlobsLeavesOverflowingTotalsWithoutABar(t *testing.T) {
	_, _, _ = startTestSession(t, "deploy", 160, 40)
	ctx, stop := InitProgress(context.Background(), "pushed")
	defer stop()

	blobs := NewBlobs()
	for name, sizes := range map[string][]int64{
		"overflowing": {1 << 62, 1 << 62},
		"negative":    {-1, 10},
	} {
		task := NewTask(ctx, "ghcr.io/acme/"+name+":latest", "image")
		task.TrackBlobs(blobs, "ghcr.io/acme/"+name, []string{"sha256:a", "sha256:b"}, sizes)
		task.s.mu.Lock()
		hasBytes, total := task.hasBytes, task.total.Load()
		task.s.mu.Unlock()
		if hasBytes || total != 0 {
			t.Errorf("%s sizes: the task tracks %d bytes, want no byte accounting", name, total)
		}
	}
}

func TestFailedBatchWithoutTasksIsSummarized(t *testing.T) {
	s, _, _ := startTestSession(t, "deploy", 120, 40)
	_, _, finishOK := TrackTransfers(context.Background(), "uploaded", "uploading shared blobs")
	finishOK(nil)
	_, _, finishCanceled := TrackTransfers(context.Background(), "pushed", "pushing")
	finishCanceled(context.Canceled)
	s.mu.Lock()
	silent := s.summary(nil)
	s.mu.Unlock()
	if silent != "" {
		t.Errorf("summary of batches without failures = %q, want none", silent)
	}

	_, _, finish := TrackTransfers(context.Background(), "staged", "staging")
	finish(errors.New(`parsing staging repository "bad repo"`))
	s.mu.Lock()
	summary := stripANSI(s.summary(errors.New("deploying images")))
	s.mu.Unlock()
	if want := "✗ staging failed in "; !strings.HasPrefix(summary, want) {
		t.Errorf("summary = %q, want it to start with %q", summary, want)
	}
}

func TestFailedRunWithNothingFinishedIsSummarized(t *testing.T) {
	s, _, _ := startTestSession(t, "deploy", 120, 40)
	s.mu.Lock()
	before := s.summary(errors.New("reading the deploy manifest"))
	s.mu.Unlock()
	if before != "" {
		t.Errorf("a run that failed before reporting progress has the summary %q, want none", before)
	}

	ctx, stop := InitProgress(context.Background(), "loaded")
	w, _ := PendingWriter(ctx, 2, "sha256:rejected")
	_, _ = w.Write([]byte("ab"))
	stop() // the commit failed: the transfer is dropped
	s.mu.Lock()
	ok := s.summary(nil)
	failed := stripANSI(s.summary(errors.New("committing data: rejected")))
	s.mu.Unlock()
	if ok != "" {
		t.Errorf("a run with nothing finished and no error has the summary %q, want none", ok)
	}
	if want := "✗ deploy failed in "; !strings.HasPrefix(failed, want) {
		t.Errorf("summary = %q, want it to start with %q", failed, want)
	}
}

func TestReadsOfAReplacedOpeningDontCount(t *testing.T) {
	blobs := &Blobs{blobs: map[blobKey]*blobProgress{}}
	observe := blobs.ReadObserver("ghcr.io/acme/api")
	first := observe("sha256:base")
	first(5)
	second := observe("sha256:base") // the upload is retried
	second(10)
	first(20) // the replaced attempt's reader is still draining
	p := blobs.get("ghcr.io/acme/api", "sha256:base")
	if got := p.read; got != 10 {
		t.Errorf("read = %d, want the 10 bytes of the current opening", got)
	}
	if got := blobs.moved.Load(); got != 10 {
		t.Errorf("moved = %d, want the 10 bytes of the current opening", got)
	}
}

func TestPrintingAfterTheLastBatchErasesItsFrameFirst(t *testing.T) {
	s, out, _ := startTestSession(t, "deploy", 100, 40)
	s.mu.Lock()
	// The last batch stopped, but its two-row frame is still on screen.
	s.paint(nil, []string{"header", "row"})
	s.mu.Unlock()
	before := len(out.String())

	Eprintf("warning: leaving blob to the ordinary push")
	Fprintln(out, "ghcr.io/acme/api:latest")

	got := out.String()[before:]
	want := beginSynchronizedUpdate + "\r\x1b[2A" +
		"\x1b[2Kwarning: leaving blob to the ordinary push\n" +
		"\x1b[2K\n\x1b[1A" + endSynchronizedUpdate +
		"ghcr.io/acme/api:latest\n"
	if got != want {
		t.Errorf("wrote\n%q\nwant\n%q", got, want)
	}
}

func TestTinyTerminalKeepsTheCountOverTheBar(t *testing.T) {
	s, _, _ := startTestSession(t, "deploy", 24, 40)
	ctx, stop := InitProgress(context.Background(), "pushed")
	defer stop()
	NewTask(ctx, "ghcr.io/acme/api:latest", "image").Start("pushing")

	header := render(s)[0]
	if !strings.Contains(header, "0/1") || strings.ContainsAny(header, "█░") {
		t.Errorf("header %q, want the count and no bar", header)
	}
}

func TestTerminalProgressStaysBelowFullWhileWorkRemains(t *testing.T) {
	s, out, _ := startTestSession(t, "deploy", 100, 40)
	ctx, stop := InitProgress(context.Background(), "pushed")
	defer stop()
	src := newSource(ctx)
	src.set(100, 100) // every blob is up, the manifest is still being written
	NewTask(ctx, "ghcr.io/acme/api:latest", "image").Start("pushing")

	s.mu.Lock()
	s.osc = true
	s.paint(nil, s.frame())
	s.mu.Unlock()
	if got := out.String(); !strings.Contains(got, "\x1b]9;4;1;99\x1b\\") {
		t.Errorf("terminal progress is not held at 99%% while an image is pushed:\n%q", got)
	}
}

func TestNestedBatchGetsItsOwnTransfers(t *testing.T) {
	s, _, _ := startTestSession(t, "deploy", 120, 40)
	outer, stopOuter := InitProgress(context.Background(), "loaded")
	defer stopOuter()
	outer = DeclareTrackers(outer, []string{"sha256:cafe"}, []int64{2})

	inner, stopInner := InitProgress(outer, "staged")
	w, _ := PendingWriter(inner, 2, "sha256:cafe")
	_, _ = w.Write([]byte("ab"))
	Transferred(inner, "sha256:cafe")
	stopInner()

	s.mu.Lock()
	defer s.mu.Unlock()
	declared := trackersFromContext(outer)["sha256:cafe"]
	if declared.state != taskQueued {
		t.Errorf("the outer batch's declared transfer is %v, want it still queued", declared.state)
	}
	if want := "✓ staged 1 blob in "; !strings.HasPrefix(stripANSI(s.summary(nil)), want) {
		t.Errorf("summary = %q, want it to start with %q", stripANSI(s.summary(nil)), want)
	}
}

func TestShortTerminalReservesCursorRow(t *testing.T) {
	for _, rows := range []int{1, 2, 3} {
		t.Run(fmt.Sprint(rows), func(t *testing.T) {
			s, _, _ := startTestSession(t, "deploy", 100, rows)
			ctx, stop := InitProgress(context.Background(), "pushed")
			defer stop()
			NewTask(ctx, "image", "image").Start("")
			lines := render(s)
			if len(lines) != rows-1 || (rows > 1 && !strings.Contains(lines[0], "img deploy")) {
				t.Errorf("frame on %d rows = %q, want %d lines starting with the header", rows, lines, rows-1)
			}
		})
	}
}

func TestTagRateStartsWithItsOwnReads(t *testing.T) {
	s, _, clock := startTestSession(t, "deploy", 160, 40)
	ctx, stop := InitProgress(context.Background(), "pushed")
	defer stop()
	blobs := NewBlobs()
	const repo = "reg.example.com/team/app"
	first := NewTask(ctx, "first", "image")
	second := NewTask(ctx, "second", "image")
	for _, task := range []*Task{first, second} {
		task.TrackBlobs(blobs, repo, []string{"layer"}, []int64{1_000_000})
	}
	first.Start("")
	read := blobs.ReadObserver(repo)("layer")
	read(800_000)
	second.Start("")
	clock.Advance(time.Second)
	lines := render(s)
	if !strings.Contains(lines[0], "800 kB/s") {
		t.Errorf("header should count the shared upload once: %q", lines[0])
	}
	if !strings.Contains(lines[2], "0.8/1.0 MB") || strings.Contains(lines[2], "/s") {
		t.Errorf("second tag should inherit completion but no rate: %q", lines[2])
	}
	read(100_000)
	if row := render(s)[2]; !strings.Contains(row, "100 kB/s") {
		t.Errorf("second tag should count only new reads: %q", row)
	}
	blobs.ReadObserver(repo)("layer")(200_000)
	if row := render(s)[2]; !strings.Contains(row, "200 kB/s") {
		t.Errorf("second tag should count a new attempt from zero: %q", row)
	}
}

func TestPresenceRetiresOnlyUncommittedReads(t *testing.T) {
	s, _, clock := startTestSession(t, "deploy", 160, 40)
	ctx, _, finish := TrackTransfers(context.Background(), "pushed", "pushing")
	defer finish(nil)
	blobs := NewBlobs()
	const repo = "reg.example.com/team/app"
	task := NewTask(ctx, "app", "image")
	task.TrackBlobs(blobs, repo, []string{"uploaded", "retried"}, []int64{1_000_000, 2_000_000})
	task.Start("")
	observe := blobs.ReadObserver(repo)
	observe("uploaded")(1_000_000)
	blobs.BlobCommitted(repo, "uploaded")
	blobs.BlobPresent(repo, "uploaded")
	read := observe("retried")
	read(500_000)
	blobs.BlobPresent(repo, "retried")
	read(100_000)
	clock.Advance(time.Second)
	lines := render(s)
	if !strings.Contains(lines[0], "1.0 MB/s") || !strings.Contains(lines[1], "3.0/3.0 MB · 1.0 MB/s") {
		t.Errorf("expected both blobs complete and only committed bytes in the rate: %q", lines)
	}
}

// A new batch cannot take over the terminal until the old ticker exits.
func TestSessionWaitsForRendererBeforeHandoff(t *testing.T) {
	s, _, _ := startTestSession(t, "deploy", 100, 40)
	b := &batch{}
	s.batches = 1
	s.stop = make(chan struct{})
	s.stopped = make(chan struct{})
	done := make(chan struct{})
	go func() {
		s.endBatch(b)
		close(done)
	}()
	<-s.stop
	if sessionMu.TryLock() {
		sessionMu.Unlock()
		t.Error("session became available before the renderer stopped")
	}
	close(s.stopped)
	<-done
}

func TestSuspendWhileLoaderOwnsTerminal(t *testing.T) {
	s, out, _ := startTestSession(t, "deploy", 100, 40)
	ctx, stop := InitProgress(context.Background(), "pushed")
	defer stop()
	task := NewTask(ctx, "image", "image")
	task.Start("")
	Flush()
	resume := Suspend()
	before := out.String()
	if !strings.HasSuffix(before, "\x1b[2A"+endSynchronizedUpdate) {
		t.Errorf("did not erase both lines before handing off the terminal: %q", before)
	}
	task.SetMessage("writing manifest")
	Flush()
	if out.String() != before {
		t.Error("redrew while the loader owned the terminal")
	}
	resume()
	if got := stripANSI(out.String()[len(before):]); !strings.Contains(got, "writing manifest") {
		t.Errorf("resumed frame did not include updated progress: %q", got)
	}
	resume = Suspend()
	stop()
	before = out.String()
	resume()
	if out.String() != before || s.lines != 0 {
		t.Error("resumed a frame after the last batch ended")
	}
}
