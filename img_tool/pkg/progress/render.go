package progress

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/term"
)

// This file implements ModeBar: a live region at the bottom of stderr. It is
// small on purpose:
//
//	img deploy  ██████████░░░░░░░░░░░░░░  2/5 · 42.1/78.3 MB · 12.3 MB/s · 3.4s
//	ghcr.io/acme/api:latest          pushing                    2.1s            ◝
//	sha256:4f1a9c0b2e7d              loading  12/40.3 MB · 8.1 MB/s  1.2s  ███░░░░░░░ ◞
//
// A header carries the bar of the whole run with the number of finished
// items, the bytes moved, the aggregate rate, how many items are queued and
// the elapsed time. Below it is one row per item that is actually in flight.
// Finished items leave the region without a trace, failures are printed above
// it as soon as they happen, and once the run is over a single summary line
// is left behind.

// refreshInterval is how often the live region is redrawn: twice per spinner
// frame, which keeps byte counts from looking stuck without costing anything
// noticeable.
const refreshInterval = 100 * time.Millisecond

// Synchronized output (DEC mode 2026) makes a supporting terminal show a
// redrawn frame at once rather than line by line; others ignore it.
const (
	beginSynchronizedUpdate = "\x1b[?2026h"
	endSynchronizedUpdate   = "\x1b[?2026l"
)

// Widths of the header bar and the row bars.
const (
	headerBarWidth    = 24
	minHeaderBarWidth = 10
	rowBarWidth       = 10
)

// The prefix column (the item's label) is as wide as the longest label, within
// these bounds.
const (
	minPrefixWidth = 15
	maxPrefixWidth = 40
)

// defaultColumns and defaultRows are used when the terminal size can't be read.
const (
	defaultColumns = 80
	defaultRows    = 24
)

type taskState int

const (
	taskQueued taskState = iota
	taskRunning
	// taskDone, taskSkipped and taskFailed are finished, and counted.
	taskDone
	taskSkipped
	taskFailed
	// taskCanceled is dropped: it never ran, or was cut short because something
	// else failed, which is the failure that is reported.
	taskCanceled
)

func (s taskState) finished() bool { return s >= taskDone }

// Task is one item of work shown in the live region: a row while it runs, a
// line above the region if it fails, and part of the count and the summary.
//
// A nil *Task is valid and does nothing, which is what NewTask returns when
// progress is not rendered as bars.
type Task struct {
	s     *session
	batch *batch
	label string
	noun  string

	// Guarded by s.mu.
	state    taskState
	message  string
	artifact string
	started  time.Time
	finished time.Time
	hasBytes bool

	total    atomic.Int64
	complete atomic.Int64
	// blobs, if set, is where the task's bytes come from instead of complete:
	// the blobs of an image being pushed (see TrackBlobs).
	blobs *blobSet
	// pending is set for a transfer that finishes once its caller reports it
	// committed (see PendingWriter), not once its bytes are written. It is set
	// before the task's writer is handed out.
	pending bool
}

// bytes returns how many of the task's bytes are complete, and how many of
// those were actually moved (rather than found at the destination), which is
// what its rate is computed from.
func (t *Task) bytes() (complete, moved int64) {
	if t.blobs != nil {
		return t.blobs.progress()
	}
	c := t.complete.Load()
	return c, c
}

// source is an aggregate byte counter without a row of its own, such as the
// update channel of a go-containerregistry pusher, which reports the bytes of
// every blob it handles as one sum. It feeds the header.
type source struct {
	batch   *batch
	started time.Time
	// progress is the source's last update, total and complete together: an
	// update is published as a whole, so that a frame never pairs the total of
	// one update with the complete count of another.
	progress atomic.Pointer[sourceProgress]
	done     atomic.Bool
}

type sourceProgress struct {
	total, complete int64
}

// set publishes the source's progress.
func (src *source) set(total, complete int64) {
	src.progress.Store(&sourceProgress{total: total, complete: complete})
}

// load returns the source's last published progress.
func (src *source) load() (total, complete int64) {
	if p := src.progress.Load(); p != nil {
		return p.total, p.complete
	}
	return 0, 0
}

// batch is one InitProgress call: a group of tasks that report while some
// operation runs, sharing the verb that describes them once finished.
type batch struct {
	verb    string
	message string
	tasks   []*Task
	sources []*source
	// blobs are the upload trackers of the batch's tasks (see TrackBlobs),
	// whose bytes read for uploads are the batch's transfer rate.
	blobs []batchBlobs
	// byDesc names the batch's blob transfers, for Transferred.
	byDesc map[string]*Task
	// Guarded by the session's mu.
	ended bool
	// err is the error the batch's operation failed with, if it reported one.
	err error
}

// batchBlobs is an upload tracker of a batch, with when it was attached.
type batchBlobs struct {
	blobs   *Blobs
	started time.Time
}

// session is the live region of one command run. Batches that run at the same
// time (a push and a load) share it; it is drawn while any batch is active.
type session struct {
	mu sync.Mutex
	// out is where the session draws, if not on stderr (see writer).
	out      io.Writer
	title    string
	explicit bool
	now      func() time.Time
	size     func() (columns, rows int)
	osc      bool

	started time.Time
	tasks   []*Task
	sources []*source
	// all is every batch the session had, for the summary.
	all     []*batch
	batches int
	paused  int // external commands using the terminal (see Suspend)
	// lines is the number of rows of the frame currently on screen.
	lines int
	// shownCells is the number of header bar cells last shown: the bar never
	// shrinks, even when a pusher discovers more bytes to transfer.
	shownCells int
	stop       chan struct{}
	stopped    chan struct{}
}

var (
	sessionMu sync.Mutex
	// current is the live region in use, if any.
	current *session
)

// output is where the live region is drawn, if not on stderr (for tests).
var output io.Writer

// newSession returns a session that draws on stderr.
func newSession(title string, explicit bool) *session {
	return &session{
		out:      output,
		title:    title,
		explicit: explicit,
		now:      time.Now,
		size:     terminalSize,
		osc:      terminalSupportsOSCProgress(),
		started:  time.Now(),
	}
}

// writer is where the session draws: stderr unless a test replaced it. Stderr
// is looked up on every write rather than kept in the session, which travels
// in contexts: a test that redirects os.Stderr still captures the region, and
// nothing written to stderr elsewhere flows through the session into what it
// reads from a context.
func (s *session) writer() io.Writer {
	if s.out != nil {
		return s.out
	}
	return os.Stderr
}

// terminalSize is the size of the terminal stderr is on, or $COLUMNS (see
// columnsFromEnv) and defaultRows if stderr is not a terminal.
func terminalSize() (columns, rows int) {
	columns, rows, err := term.GetSize(int(os.Stderr.Fd()))
	if err != nil || columns <= 0 {
		return columnsFromEnv(), defaultRows
	}
	return columns, rows
}

// Begin starts the live region of a whole command run in ModeBar, titled
// "img <title>", and returns the function that ends it: call it with the
// command's error once it is done. Progress reported in between, from any
// number of InitProgress batches, accumulates in one header and one summary
// line.
//
// Without Begin, every InitProgress batch that doesn't overlap another one gets
// a live region and a summary of its own.
//
// Outside of ModeBar, or when a live region is already in use, Begin does
// nothing.
func Begin(title string) func(error) {
	if CurrentMode() != ModeBar {
		return func(error) {}
	}
	sessionMu.Lock()
	defer sessionMu.Unlock()
	if current != nil {
		return func(error) {}
	}
	s := newSession(title, true)
	current = s
	var once sync.Once
	return func(err error) {
		once.Do(func() {
			sessionMu.Lock()
			defer sessionMu.Unlock()
			if current == s {
				current = nil
			}
			s.end(err)
		})
	}
}

// startBatch attaches a new batch to the live region, starting one if none is
// in use, and returns it with the function that detaches it again.
func startBatch(verb, message string) (*session, *batch, func()) {
	// Lock order: sessionMu, then s.mu. The batch is attached before sessionMu
	// is released, so that endBatch can't retire the session in between.
	sessionMu.Lock()
	s := current
	if s == nil {
		s = newSession("", false)
		current = s
	}
	b := &batch{verb: verb, message: message}
	s.mu.Lock()
	s.all = append(s.all, b)
	s.batches++
	if s.batches == 1 {
		s.startRendering()
	}
	s.mu.Unlock()
	sessionMu.Unlock()

	var once sync.Once
	return s, b, func() {
		once.Do(func() { s.endBatch(b) })
	}
}

// endBatch detaches b. Its tasks that are still queued or running never
// reported an outcome - their operation stopped before they finished, which is
// the error to report - so they are dropped rather than counted as done. Once
// no batch is left the region is erased, and an implicit session ends with its
// summary line.
func (s *session) endBatch(b *batch) {
	// Keep the session until its renderer has stopped and its frame is gone.
	// Otherwise a new batch could start a second renderer during the wait.
	sessionMu.Lock()
	defer sessionMu.Unlock()
	s.mu.Lock()
	now := s.now()
	for _, t := range b.tasks {
		if !t.state.finished() {
			t.state = taskCanceled
			t.finished = now
		}
	}
	b.ended = true
	for _, src := range b.sources {
		src.done.Store(true)
	}
	s.batches--
	if s.batches > 0 {
		s.mu.Unlock()
		return
	}
	close(s.stop)
	s.mu.Unlock()
	<-s.stopped

	s.mu.Lock()
	s.paint(nil, nil)
	if s.paused == 0 {
		s.clearOSC()
	}
	// The next batch starts with a bar of its own work.
	s.shownCells = 0
	s.mu.Unlock()
	if !s.explicit && current == s {
		current = nil
		s.end(nil)
	}
}

// end prints the summary line of the session.
func (s *session) end(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if line := s.summary(err); line != "" {
		fmt.Fprintln(s.writer(), line)
	}
}

// startRendering starts redrawing the region periodically. Called with s.mu
// held, when the first batch attaches.
func (s *session) startRendering() {
	s.stop = make(chan struct{})
	s.stopped = make(chan struct{})
	stop, stopped := s.stop, s.stopped
	s.paint(nil, s.frame())
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(refreshInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				s.mu.Lock()
				s.paint(nil, s.frame())
				s.mu.Unlock()
			}
		}
	}()
}

// println prints lines above the live region, which is redrawn below them.
// Called with s.mu held.
func (s *session) println(lines ...string) {
	switch {
	case s.batches > 0:
		s.paint(lines, s.frame())
	case s.lines > 0:
		// The last batch stopped, but its frame is not erased yet: erase it,
		// or the lines would move the rows the erasing goes back up to.
		s.paint(lines, nil)
	default:
		w := s.writer()
		for _, line := range lines {
			fmt.Fprintln(w, line)
		}
	}
}

// paint replaces the frame on screen with frame, after printing the lines in
// above. Each row is erased just before it is rewritten rather than all at
// once, so a terminal without synchronized output doesn't flicker. Called with
// s.mu held.
func (s *session) paint(above, frame []string) {
	if s.lines == 0 && len(above) == 0 && len(frame) == 0 {
		return
	}
	var b strings.Builder
	b.WriteString(beginSynchronizedUpdate)
	if s.lines > 0 {
		fmt.Fprintf(&b, "\r\x1b[%dA", s.lines)
	}
	for _, line := range above {
		b.WriteString("\x1b[2K")
		b.WriteString(line)
		b.WriteString("\n")
	}
	for _, line := range frame {
		b.WriteString("\x1b[2K")
		b.WriteString(line)
		b.WriteString("\n")
	}
	// Erase what is left of a taller previous frame and return to the end of
	// this one.
	if leftover := s.lines - len(above) - len(frame); leftover > 0 {
		for range leftover {
			b.WriteString("\x1b[2K\n")
		}
		fmt.Fprintf(&b, "\x1b[%dA", leftover)
	}
	if s.osc && frame != nil {
		fraction, _, failed := s.fraction()
		state := 1
		if failed > 0 {
			state = 2
		}
		percent := min(max(int(fraction*100), 0), 100)
		if !s.allDone() {
			// Like the header's bar, not full while anything is unfinished.
			percent = min(percent, 99)
		}
		fmt.Fprintf(&b, "\x1b]9;4;%d;%d\x1b\\", state, percent)
	}
	b.WriteString(endSynchronizedUpdate)
	_, _ = io.WriteString(s.writer(), b.String())
	s.lines = len(frame)
}

// clearOSC removes the terminal's progress indicator. Called with s.mu held.
func (s *session) clearOSC() {
	if s.osc {
		_, _ = io.WriteString(s.writer(), "\x1b]9;4;0;0\x1b\\")
	}
}

// counts returns the number of finished, counted and queued tasks. Called with
// s.mu held.
func (s *session) counts() (finished, total, queued, failed int) {
	for _, t := range s.tasks {
		switch t.state {
		case taskCanceled:
			continue
		case taskQueued:
			queued++
		case taskFailed:
			failed++
		}
		if t.state.finished() {
			finished++
		}
		total++
	}
	return finished, total, queued, failed
}

// byteTotals sums the byte progress of the tasks and sources that have a byte
// total. Finished tasks count as complete. Called with s.mu held.
func (s *session) byteTotals() (complete, total int64) {
	for _, t := range s.tasks {
		// A batch with an aggregate counter has its bytes counted there, once:
		// its tasks' blobs overlap when images share layers.
		if !t.hasBytes || t.state == taskCanceled || len(t.batch.sources) > 0 {
			continue
		}
		size := t.total.Load()
		if size <= 0 {
			continue
		}
		total = addSaturating(total, size)
		if t.state.finished() {
			complete = addSaturating(complete, size)
		} else {
			c, _ := t.bytes()
			complete = addSaturating(complete, min(c, size))
		}
	}
	for _, src := range s.sources {
		size, c := src.load()
		if size <= 0 {
			continue
		}
		total = addSaturating(total, size)
		complete = addSaturating(complete, min(c, size))
	}
	return complete, total
}

// addSaturating adds two non-negative byte counts, stopping at the largest
// int64 rather than wrapping around to a negative one.
func addSaturating(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

// fraction is how far the run is, in [0, 1], with the share of it that is
// failed tasks. Bytes pace the bar when there are any; otherwise finished
// tasks do. Called with s.mu held.
func (s *session) fraction() (fraction, failedShare float64, failed int) {
	finished, total, _, failed := s.counts()
	if total > 0 {
		failedShare = float64(failed) / float64(total)
	}
	if complete, size := s.byteTotals(); size > 0 {
		return float64(complete) / float64(size), failedShare, failed
	}
	if total == 0 {
		return 0, 0, 0
	}
	return float64(finished) / float64(total), failedShare, failed
}

// rate is the aggregate transfer rate, in bytes per second, of the transfers
// in flight: the bytes actually moved, not those credited for blobs the
// destination had already. A batch with an aggregate counter (a pusher's)
// can't tell the two apart, so its rate is that of its upload trackers, or
// none. Called with s.mu held.
func (s *session) rate(now time.Time) (float64, bool) {
	sum, any := 0.0, false
	for _, t := range s.tasks {
		// Upload trackers are summed once per batch below, even without a source.
		if t.state != taskRunning || !t.hasBytes || t.blobs != nil || len(t.batch.sources) > 0 {
			continue
		}
		_, moved := t.bytes()
		if r, ok := averageRate(moved, t.started, now); ok {
			sum += r
			any = true
		}
	}
	for _, b := range s.all {
		if b.ended {
			continue
		}
		for _, bb := range b.blobs {
			if r, ok := averageRate(bb.blobs.moved.Load(), bb.started, now); ok {
				sum += r
				any = true
			}
		}
	}
	return sum, any
}

// averageRate is the average rate of a transfer since it started: a sampled
// rate would report whichever moment it caught. It is
// not reported for the first half second, nor before anything moved.
func averageRate(moved int64, started, now time.Time) (float64, bool) {
	seconds := now.Sub(started).Seconds()
	if seconds <= 0.5 || moved <= 0 {
		return 0, false
	}
	return float64(moved) / seconds, true
}

// prefixWidth is the width of the label column: the longest label, so that
// it holds still while items come and go. Called with s.mu held.
func (s *session) prefixWidth(columns int) int {
	width := minPrefixWidth
	for _, t := range s.tasks {
		width = max(width, visibleWidth(t.label))
	}
	return min(width, maxPrefixWidth, max(columns/2, minPrefixWidth))
}

// rowLayout is what fits on a row at a terminal width, decided from the widths
// that hold still during a run - the terminal and the label column - so that a
// row doesn't gain and lose cells as its message changes. Each cell goes in
// order of how much it says: the bytes first, then the row bar, then the
// artifact.
type rowLayout struct {
	bar      bool
	bytes    bool
	artifact bool
}

func fitRows(columns, prefixWidth int) rowLayout {
	free := columns - prefixWidth
	return rowLayout{
		bar:      free >= 46,
		bytes:    free >= 70,
		artifact: free >= 100,
	}
}

// frame renders the live region: the header and a row per running task.
// Called with s.mu held.
func (s *session) frame() []string {
	if s.paused > 0 {
		return nil
	}
	now := s.now()
	columns, rows := s.size()
	if columns <= 0 {
		columns = defaultColumns
	}
	if rows <= 0 {
		rows = defaultRows
	}
	// Leave the last column alone: writing to it makes some terminals wrap.
	width := max(columns-1, 1)

	// paint ends each line with a newline. Reserve a row for the cursor.
	if rows == 1 {
		return nil
	}
	lines := []string{s.header(now, width)}
	if rows == 2 {
		return lines
	}

	var running []*Task
	for _, t := range s.tasks {
		if t.state == taskRunning {
			running = append(running, t)
		}
	}
	// The frame must fit the screen, or it can't be erased again: keep a row
	// for the header and one to spare.
	maxRows := rows - 2
	hidden := 0
	if len(running) > maxRows {
		hidden = len(running) - (maxRows - 1)
		running = running[:maxRows-1]
	}
	prefixWidth := s.prefixWidth(columns)
	layout := fitRows(columns, prefixWidth)
	for _, t := range running {
		lines = append(lines, t.row(now, width, prefixWidth, layout))
	}
	if hidden > 0 {
		lines = append(lines, truncate(dim(fmt.Sprintf("… and %d more", hidden)), width))
	}
	return lines
}

// allDone reports whether everything the session counts is finished: every
// task, and every aggregate counter. Called with s.mu held.
func (s *session) allDone() bool {
	finished, total, _, _ := s.counts()
	if total == 0 || finished < total {
		return false
	}
	for _, src := range s.sources {
		if !src.done.Load() {
			return false
		}
	}
	return true
}

// header renders the header row. Called with s.mu held.
func (s *session) header(now time.Time, width int) string {
	title := ansiBold + ansiMagenta + "img" + ansiReset
	if s.title != "" {
		title += " " + dim(s.title)
	}

	finished, total, queued, _ := s.counts()
	fraction, failedShare, _ := s.fraction()
	allDone := s.allDone()

	// The status: the count first, then what can be given up when the
	// terminal is narrow, in order: the bytes, the rate, the queue.
	count := fmt.Sprintf("%d/%d", finished, total)
	var bytes, rate, queue string
	if complete, size := s.byteTotals(); size > 0 {
		bytes = formatTransfer(complete, size)
	}
	if r, ok := s.rate(now); ok {
		rate = formatBytes(int64(r+0.5)) + "/s"
	}
	if queued > 0 {
		queue = fmt.Sprintf("%d queued", queued)
	}
	elapsed := formatElapsed(now.Sub(s.started))

	status := func() string {
		parts := []string{count}
		for _, part := range []string{bytes, rate, queue} {
			if part != "" {
				parts = append(parts, part)
			}
		}
		return strings.Join(append(parts, elapsed), " · ")
	}
	fixed := func() int { return visibleWidth(title) + 4 + visibleWidth(status()) }
	for _, drop := range []*string{&bytes, &rate, &queue} {
		if width-fixed() >= minHeaderBarWidth {
			break
		}
		*drop = ""
	}
	if width-fixed() < minHeaderBarWidth {
		// Not even the smallest bar fits beside the title and the count: the
		// count says more.
		return truncate(title+"  "+status(), width)
	}
	barWidth := min(width-fixed(), headerBarWidth)

	cells := filledCells(fraction, barWidth, allDone)
	// The bar never shrinks: a pusher only learns a blob's size once it starts
	// on it, which would otherwise move the bar backwards.
	if cells < s.shownCells && s.shownCells <= barWidth {
		cells = s.shownCells
	}
	if !allDone {
		cells = min(cells, barWidth-1)
	}
	s.shownCells = cells
	failed := min(int(failedShare*float64(barWidth)+0.5), cells)

	return truncate(title+"  "+bar(barWidth, cells, failed)+"  "+status(), width)
}

// row renders the row of a running task. Called with s.mu held.
func (t *Task) row(now time.Time, width, prefixWidth int, layout rowLayout) string {
	prefix := padRight(truncateLeft(t.label, prefixWidth), prefixWidth)

	message := t.message
	if message == "" {
		message = t.batch.message
	}
	complete, moved := t.bytes()
	total := t.total.Load()
	if t.hasBytes && layout.bytes && (complete > 0 || total > 0) {
		message += "  " + formatTransfer(complete, total)
		if r, ok := averageRate(moved, t.started, now); ok {
			message += " · " + formatBytes(int64(r+0.5)) + "/s"
		}
	}

	var right strings.Builder
	if t.artifact != "" && layout.artifact {
		right.WriteString(dim(t.artifact))
		right.WriteString("  ")
	}
	right.WriteString(formatElapsed(now.Sub(t.started)))
	if layout.bar {
		right.WriteString("  ")
		if t.hasBytes && total > 0 {
			fraction := float64(min(complete, total)) / float64(total)
			right.WriteString(bar(rowBarWidth, filledCells(fraction, rowBarWidth, false), 0))
		} else {
			// Hold the bar's place so the elapsed times still line up.
			right.WriteString(strings.Repeat(" ", rowBarWidth))
		}
	}
	right.WriteString(" ")
	right.WriteString(spinnerFrame(now.Sub(t.started)))

	available := width - prefixWidth - 2 - visibleWidth(right.String())
	if available < 1 {
		return truncate(prefix+" "+message, width)
	}
	return prefix + " " + padRight(truncate(message, available), available) + " " + right.String()
}

// summary renders the line left behind once the session is over, or "" if it
// had nothing to report. Called with s.mu held.
func (s *session) summary(err error) string {
	type group struct {
		key   string
		count int
		text  func(count int) string
	}
	var groups []*group
	index := map[string]*group{}
	add := func(key string, text func(int) string) {
		g, ok := index[key]
		if !ok {
			g = &group{key: key, text: text}
			index[key] = g
			groups = append(groups, g)
		}
		g.count++
	}
	failed := 0
	for _, t := range s.tasks {
		switch t.state {
		case taskDone:
			verb, noun := t.batch.verb, t.noun
			add("done "+verb+" "+noun, func(n int) string {
				return strings.TrimSpace(fmt.Sprintf("%s %d %s", verb, n, plural(n, noun)))
			})
		case taskSkipped:
			noun := t.noun
			add("skipped "+noun, func(n int) string {
				return strings.TrimSpace(fmt.Sprintf("%d %s already present", n, plural(n, noun)))
			})
		case taskFailed:
			failed++
		}
	}
	// A batch whose operation failed without any of its tasks failing - before
	// they started, say - says so itself.
	var failedBatches []string
	for _, b := range s.all {
		if b.err == nil || slices.ContainsFunc(b.tasks, func(t *Task) bool { return t.state == taskFailed }) {
			continue
		}
		failedBatches = append(failedBatches, strings.TrimSpace(b.message+" failed"))
	}
	if len(groups) == 0 && failed == 0 && len(failedBatches) == 0 {
		// Nothing finished, but the run reported progress before it failed:
		// close it with its failure. A run that failed before any progress,
		// or that had nothing to do, stays silent.
		if err == nil || len(s.all) == 0 {
			return ""
		}
		what := strings.TrimSpace(s.title + " failed")
		return fmt.Sprintf("%s %s in %s", iconError, what, formatElapsed(s.now().Sub(s.started)))
	}
	var parts []string
	for _, g := range groups {
		parts = append(parts, g.text(g.count))
	}
	if failed > 0 {
		parts = append(parts, fmt.Sprintf("%d failed", failed))
	}
	parts = append(parts, failedBatches...)
	icon := iconSuccess
	if failed > 0 || len(failedBatches) > 0 || err != nil {
		icon = iconError
	}
	return fmt.Sprintf("%s %s in %s", icon, strings.Join(parts, " · "), formatElapsed(s.now().Sub(s.started)))
}

// newTask adds a queued task to the batch. Called with s.mu held.
func (s *session) newTask(b *batch, label, noun string) *Task {
	t := &Task{s: s, batch: b, label: label, noun: noun, state: taskQueued}
	s.tasks = append(s.tasks, t)
	b.tasks = append(b.tasks, t)
	return t
}

// start marks the task as running, with message as its phase if not empty.
// Called with s.mu held.
func (t *Task) start(message string) {
	if t.state != taskQueued {
		if message != "" && t.state == taskRunning {
			t.message = message
		}
		return
	}
	t.state = taskRunning
	t.started = t.s.now()
	if t.blobs != nil {
		t.blobs.start()
	}
	if message != "" {
		t.message = message
	}
}

// finish records the task's outcome, printing a line above the region if it
// failed. Finishing a finished task does nothing. Called with s.mu held.
func (t *Task) finish(state taskState, err error) {
	if t.state.finished() {
		return
	}
	now := t.s.now()
	if t.started.IsZero() {
		t.started = now
	}
	t.state = state
	t.finished = now
	if state == taskFailed {
		columns, _ := t.s.size()
		prefix := padRight(t.label, t.s.prefixWidth(columns))
		reason := "failed"
		if err != nil {
			reason += ": " + firstLine(err.Error())
		}
		t.s.println(fmt.Sprintf("%s %s  %s · %s", iconError, prefix, formatElapsed(now.Sub(t.started)), reason))
	}
}

// add counts n more bytes moved, finishing the task once its total is reached.
func (t *Task) add(n int64) {
	complete := t.complete.Add(n)
	if total := t.total.Load(); !t.pending && total > 0 && complete >= total {
		t.s.mu.Lock()
		t.finish(taskDone, nil)
		t.s.mu.Unlock()
	}
}

// NewTask declares an item of work - an image to push, a blob to upload - in
// the live region of the InitProgress batch in ctx. The task is queued: it is
// counted, but gets no row until it is started. Its label names it in its row,
// and noun names what it is in the summary line ("image": "pushed 3 images").
//
// Outside of ModeBar, or without a batch in ctx, NewTask returns nil, which is
// a valid task that does nothing.
func NewTask(ctx context.Context, label, noun string) *Task {
	if CurrentMode() != ModeBar {
		return nil
	}
	b, s := batchFromContext(ctx)
	if b == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.newTask(b, label, noun)
}

// Start shows the task as running, with message (e.g. "pushing") as what it
// is doing. An empty message shows the batch's message.
func (t *Task) Start(message string) {
	if t == nil {
		return
	}
	t.s.mu.Lock()
	defer t.s.mu.Unlock()
	t.start(message)
}

// SetMessage changes what the running task shows it is doing.
func (t *Task) SetMessage(message string) {
	if t == nil {
		return
	}
	t.s.mu.Lock()
	defer t.s.mu.Unlock()
	t.message = message
}

// SetArtifact sets the dim detail shown in the task's row on wide terminals,
// such as the digest of the manifest it pushes.
func (t *Task) SetArtifact(artifact string) {
	if t == nil {
		return
	}
	t.s.mu.Lock()
	defer t.s.mu.Unlock()
	t.artifact = artifact
}

// Done finishes the task with the outcome of its work. A failure is printed
// above the live region right away; a task canceled because something else
// failed is dropped, as the failure that canceled it is the one to report.
func (t *Task) Done(err error) {
	if t == nil {
		return
	}
	state := taskDone
	switch {
	case err == nil:
	case errors.Is(err, context.Canceled):
		state = taskCanceled
	default:
		state = taskFailed
	}
	t.s.mu.Lock()
	defer t.s.mu.Unlock()
	t.finish(state, err)
}

// columnsFromEnv is the terminal width $COLUMNS gives, for when the size of
// stderr can't be read, or defaultColumns.
func columnsFromEnv() int {
	if columns, err := strconv.Atoi(os.Getenv("COLUMNS")); err == nil && columns > 0 {
		return columns
	}
	return defaultColumns
}

// Suspend clears the current live region while a subprocess writes directly
// to the terminal. Transfers keep reporting. Call the returned function when
// the subprocess exits to resume drawing any remaining work.
func Suspend() func() {
	sessionMu.Lock()
	defer sessionMu.Unlock()
	s := current
	if s == nil {
		return func() {}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.paused == 0 && s.lines > 0 {
		s.paint(nil, nil)
		s.clearOSC()
	}
	s.paused++
	return sync.OnceFunc(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.paused--
		if s.paused == 0 && s.batches > 0 {
			s.paint(nil, s.frame())
		}
	})
}

// Flush redraws the live region now, if one is drawn, rather than at its next
// refresh.
func Flush() {
	sessionMu.Lock()
	defer sessionMu.Unlock()
	s := current
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.batches > 0 {
		s.paint(nil, s.frame())
	}
}

// terminalSupportsOSCProgress reports whether the terminal shows OSC 9;4
// progress (a progress indicator in its tab or title bar), from the
// environment variables of the terminals known to support it.
func terminalSupportsOSCProgress() bool {
	_, windowsTerminal := os.LookupEnv("WT_SESSION")
	_, vte := os.LookupEnv("VTE_VERSION")
	switch os.Getenv("TERM_PROGRAM") {
	case "ghostty", "vscode", "iTerm.app":
		return true
	case "WezTerm", "Alacritty", "tmux":
		// tmux would need its passthrough escape, which this doesn't do.
		return false
	}
	return windowsTerminal || vte
}

// Abandon drops the task without an outcome of its own, for work handed over
// to something else: it leaves the region, and is neither counted nor
// summarized.
func (t *Task) Abandon() {
	if t == nil {
		return
	}
	t.s.mu.Lock()
	defer t.s.mu.Unlock()
	t.finish(taskCanceled, nil)
}

// Eprintf prints a message on stderr, above the live region when one is drawn
// so that it doesn't tear the region apart. Use it for anything printed on
// stderr while progress may be reported.
func Eprintf(format string, args ...any) {
	message := strings.TrimSuffix(fmt.Sprintf(format, args...), "\n")
	sessionMu.Lock()
	defer sessionMu.Unlock()
	s := current
	if s == nil {
		fmt.Fprintln(os.Stderr, message)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.println(strings.Split(message, "\n")...)
}

// Fprintf is fmt.Fprintf for output that may be printed while the live region
// is drawn, such as the references a deploy printed on stdout while another of
// its batches is still running: the region is erased first and redrawn below
// the output.
func Fprintf(w io.Writer, format string, args ...any) {
	sessionMu.Lock()
	defer sessionMu.Unlock()
	s := current
	if s == nil {
		fmt.Fprintf(w, format, args...)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Erase a frame that is on screen - also that of a batch that just stopped,
	// which is erased after its last refresh - and redraw it only if a batch
	// is still active.
	if s.lines > 0 {
		s.paint(nil, nil)
	}
	fmt.Fprintf(w, format, args...)
	if s.batches > 0 {
		s.paint(nil, s.frame())
	}
}

// Fprintln is fmt.Fprintln for output that may be printed while the live
// region is drawn; see Fprintf.
func Fprintln(w io.Writer, args ...any) {
	Fprintf(w, "%s", fmt.Sprintln(args...))
}
