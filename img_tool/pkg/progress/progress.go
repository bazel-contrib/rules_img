package progress

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"

	"github.com/google/go-containerregistry/pkg/logs"
	v1 "github.com/google/go-containerregistry/pkg/v1"
)

type contextKey string

const (
	batchKey    contextKey = "progressBatch"
	trackersKey contextKey = "progressTrackers"
	logVerbKey  contextKey = "progressLogVerb"
)

// batchContext is what InitProgress puts in the context in ModeBar.
type batchContext struct {
	s *session
	b *batch
}

// InitProgress starts progress reporting for multiple concurrent operations.
// Returns a context to hand to the reporting functions below and a stop
// function to call when done.
//
// doneMessage describes a finished transfer ("pushed", "loaded"): it is the
// verb of the summary line in ModeBar ("pushed 3 images") and of the per-blob
// lines in ModeLog.
//
// In ModeBar, batches that run at the same time share one live region (see
// Begin): it is drawn while any of them is active.
//
// Usage:
//
//	ctx, stop := progress.InitProgress(ctx, "pushed")
//	defer stop()
func InitProgress(ctx context.Context, doneMessage string) (context.Context, func()) {
	return initProgress(ctx, doneMessage, "")
}

// initProgress is InitProgress with the message shown by the batch's running
// tasks that don't set one of their own.
func initProgress(ctx context.Context, doneMessage, message string) (context.Context, func()) {
	switch CurrentMode() {
	case ModeBar:
		// fall through to the live region setup below
	case ModeLog:
		return context.WithValue(ctx, logVerbKey, doneMessage), func() {}
	default:
		return ctx, func() {} // no-op when progress is not reported
	}
	if message == "" {
		message = presentTense(doneMessage)
	}
	s, b, stop := startBatch(doneMessage, message)
	return context.WithValue(ctx, batchKey, batchContext{s: s, b: b}), stop
}

// presentTense turns the verb of a finished transfer into the message of one
// in flight: "pushed" into "pushing".
func presentTense(verb string) string {
	switch verb {
	case "":
		return ""
	case "staged":
		return "staging"
	}
	if stem, ok := strings.CutSuffix(verb, "ed"); ok {
		return stem + "ing"
	}
	return verb
}

// batchFromContext retrieves the live region batch from the context, if any.
func batchFromContext(ctx context.Context) (*batch, *session) {
	if bc, ok := ctx.Value(batchKey).(batchContext); ok {
		return bc.b, bc.s
	}
	return nil, nil
}

// trackersFromContext retrieves the pre-declared tasks from the context, if any.
func trackersFromContext(ctx context.Context) map[string]*Task {
	if trackers, ok := ctx.Value(trackersKey).(map[string]*Task); ok {
		return trackers
	}
	return nil
}

// logVerbFromContext retrieves the verb describing a finished transfer
// ("pushed", "loaded") from the context, as set by InitProgress. It reports
// false if the context was not derived from an InitProgress context, in which
// case nothing is reported - just like ModeBar reports nothing without a
// batch in the context.
func logVerbFromContext(ctx context.Context) (string, bool) {
	verb, ok := ctx.Value(logVerbKey).(string)
	return verb, ok
}

// DeclareTrackers declares a queued blob transfer per name, in order, so that
// the live region counts all of them from the start and the bar is paced by
// their sizes before any of them starts.
//
// The declared transfers are attached to the context and are used by Writer and
// CompletedWriter for a matching name. Names that were not declared get a
// transfer of their own when they are reported.
//
// Usage:
//
//	ctx, stop := progress.InitProgress(ctx, "loaded")
//	defer stop()
//
//	// Declare all transfers upfront in the desired order
//	ctx = progress.DeclareTrackers(ctx, []string{"layer1", "layer2", "layer3"}, sizes)
//
//	// Later, when actually processing each layer, its declared transfer starts
//	pw, _ := progress.Writer(ctx, size1, "layer1")
func DeclareTrackers(ctx context.Context, names []string, sizes []int64) context.Context {
	if CurrentMode() != ModeBar {
		return ctx
	}
	b, s := batchFromContext(ctx)
	if b == nil {
		return ctx
	}
	if len(names) != len(sizes) {
		panic("DeclareTrackers: names and sizes length mismatch")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	trackers := make(map[string]*Task, len(names))
	for i, name := range names {
		t := s.newTask(b, barLabel(name), "blob")
		t.hasBytes = true
		t.total.Store(sizes[i])
		trackers[name] = t
	}
	return context.WithValue(ctx, trackersKey, trackers)
}

// blobTask returns the declared transfer for desc, or a new one. Called with
// s.mu held.
func blobTask(ctx context.Context, s *session, b *batch, size int64, desc string) *Task {
	// A nested batch inherits the declarations of the one around it, but they
	// are not its transfers.
	t, ok := trackersFromContext(ctx)[desc]
	if !ok || t.batch != b {
		t = s.newTask(b, barLabel(desc), "blob")
		t.hasBytes = true
	}
	t.total.Store(size)
	if b.byDesc == nil {
		b.byDesc = map[string]*Task{}
	}
	b.byDesc[desc] = t
	return t
}

// Writer creates an io.Writer that tracks progress for a single transfer.
// The io.Writer should be used with io.MultiWriter to track progress while
// writing to a destination.
//
// In ModeBar, the transfer gets a row in the live region, with its bytes, its
// rate and a bar, and leaves it once size bytes were written; use
// PendingWriter for a transfer that only counts once the destination committed
// it. A transfer declared with DeclareTrackers is used if one exists for desc.
// ModeLog doesn't report a transfer while it is in flight; call Transferred
// once it finished.
//
// Returns an error if progress bars are requested but there is no InitProgress
// batch in the context.
//
// Usage:
//
//	ctx, stop := progress.InitProgress(ctx, "pushed")
//	defer stop()
//
//	pw, err := progress.Writer(ctx, size, digest)
//	if err != nil { return err }
//	io.Copy(io.MultiWriter(destFile, pw), srcReader)
//	progress.Transferred(ctx, digest)
func Writer(ctx context.Context, size int64, desc string) (io.Writer, error) {
	return writer(ctx, size, desc, false)
}

// PendingWriter is Writer for a transfer whose bytes only count once the
// destination committed them, such as a blob written into a content store
// that may still reject it: in ModeBar, the transfer keeps its row once its
// bytes are written, and finishes when Transferred reports it committed. If
// it never is, it is dropped when its batch stops, rather than counted.
func PendingWriter(ctx context.Context, size int64, desc string) (io.Writer, error) {
	return writer(ctx, size, desc, true)
}

func writer(ctx context.Context, size int64, desc string, pending bool) (io.Writer, error) {
	if CurrentMode() != ModeBar {
		return io.Discard, nil
	}
	b, s := batchFromContext(ctx)
	if b == nil {
		return nil, errors.New("no progress writer in context")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	t := blobTask(ctx, s, b, size, desc)
	t.pending = pending
	t.start("")
	if size == 0 && !pending {
		t.finish(taskDone, nil)
	}
	return &taskWriter{task: t}, nil
}

// Transferred reports a transfer that finished, once its bytes are committed at
// the destination: crane's "pushed blob: <desc>" line in ModeLog, with the verb
// taken from InitProgress's doneMessage ("pushed", "loaded").
//
// In ModeBar, it finishes the transfer of the matching PendingWriter (that of
// a Writer finishes as its bytes are written).
func Transferred(ctx context.Context, desc string) {
	switch CurrentMode() {
	case ModeBar:
		b, s := batchFromContext(ctx)
		if b == nil {
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if t, ok := b.byDesc[desc]; ok {
			t.finish(taskDone, nil)
		}
	case ModeLog:
		if verb, ok := logVerbFromContext(ctx); ok {
			logs.Progress.Printf("%s blob: %s", verb, desc)
		}
	}
}

// CompletedWriter reports a transfer that was not needed because the
// destination already had the blob: it counts as finished in ModeBar (and as
// "already present" in the summary line) without ever getting a row, and is
// crane's "existing blob" line in ModeLog.
func CompletedWriter(ctx context.Context, size int64, desc string) error {
	switch CurrentMode() {
	case ModeBar:
		// fall through to the task setup below
	case ModeLog:
		if _, ok := logVerbFromContext(ctx); ok {
			logs.Progress.Printf("existing blob: %s", desc)
		}
		return nil
	default:
		return nil
	}

	b, s := batchFromContext(ctx)
	if b == nil {
		return errors.New("no progress writer in context")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t := blobTask(ctx, s, b, size, desc)
	t.complete.Store(size)
	t.finish(taskSkipped, nil)
	return nil
}

type taskWriter struct {
	task *Task
}

func (tw *taskWriter) Write(p []byte) (int, error) {
	tw.task.add(int64(len(p)))
	return len(p), nil
}

// barLabel shortens a digest to the first 12 hex characters, which is what the
// rows of the live region are labelled with - a full digest would take up the
// whole row. Descriptions that are not digests are used as they are. The log
// lines always carry the full digest, like crane's do.
func barLabel(desc string) string {
	_, hex, ok := strings.Cut(desc, ":")
	if !ok || len(hex) <= shortDigestLength {
		return desc
	}
	for _, c := range hex {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return desc
		}
	}
	return hex[:shortDigestLength]
}

// shortDigestLength is the number of hex characters of a digest shown in a
// row's label.
const shortDigestLength = 12

// ShortDigest shortens a digest the way the live region labels blobs.
func ShortDigest(digest string) string {
	return barLabel(digest)
}

// transferUpdateBuffer is the capacity of the channel handed to
// remote.WithProgress. go-containerregistry sends an update per chunk written, so
// the buffer keeps a burst of uploads from blocking on the drain goroutine.
const transferUpdateBuffer = 256

// TrackTransfers starts progress reporting for a batch of registry transfers
// and returns the context for the batch's tasks (see NewTask) and the channel
// to hand to remote.WithProgress.
//
// doneVerb labels a finished transfer ("pushed", "uploaded") in the summary
// line; label is what the batch's running tasks show they are doing unless
// they say otherwise ("pushing", "uploading shared blobs"). go-containerregistry
// reports the bytes of all of a pusher's transfers as one sum, which paces the
// header of the live region. Call finish with the batch's error (nil on
// success) once every transfer has completed: it closes the channel, drains
// it, and tears the reporting down. Calling it more than once is a no-op, so
// it is safe to call it on an early-return path and from a deferred call.
//
// Usage:
//
//	ctx, updates, finish := progress.TrackTransfers(ctx, "pushed", "pushing")
//	pusher, err := remote.NewPusher(append(opts, remote.WithProgress(updates))...)
//	if err != nil {
//		finish(err)
//		return err
//	}
//	defer func() { finish(retErr) }()
func TrackTransfers(ctx context.Context, doneVerb, label string) (context.Context, chan v1.Update, func(error)) {
	ctx, stop := initProgress(ctx, doneVerb, label)
	src := newSource(ctx)

	updates := make(chan v1.Update, transferUpdateBuffer)
	var drained sync.WaitGroup
	drained.Add(1)
	go func() {
		defer drained.Done()
		for update := range updates {
			if src != nil && update.Error == nil {
				src.set(update.Total, update.Complete)
			}
		}
	}()

	var once sync.Once
	return ctx, updates, func(err error) {
		once.Do(func() {
			close(updates)
			drained.Wait()
			if src != nil {
				src.done.Store(true)
				// A failure that cancels the batch's work is not one of its own.
				if err != nil && !errors.Is(err, context.Canceled) {
					_, s := batchFromContext(ctx)
					s.mu.Lock()
					src.batch.err = err
					s.mu.Unlock()
				}
			}
			stop()
		})
	}
}

// newSource adds an aggregate byte counter to the batch in ctx, or returns nil
// if there is none.
func newSource(ctx context.Context) *source {
	b, s := batchFromContext(ctx)
	if b == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	src := &source{batch: b, started: s.now()}
	s.sources = append(s.sources, src)
	b.sources = append(b.sources, src)
	return src
}
