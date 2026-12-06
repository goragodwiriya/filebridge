package transfer

import (
	"archive/tar"
	"context"
	"errors"
	"io"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/goragodwiriya/filebridge/internal/fsx"
)

// Tuning. Variables, so the tests can shrink them.
var (
	// Files below smallFile travel in tar batches when both ends can stream
	// tar: one stream per batch instead of an open/write/close per file.
	smallFile   int64 = 1 << 20
	batchFiles        = 2000
	batchBytes  int64 = 64 << 20
	batchLinger       = 150 * time.Millisecond

	// Files from bigFile up move as several ranges at once, each over its
	// own channel, when both ends can read and write at offsets. One SSH
	// channel carries at most its window per round trip; four carry four.
	bigFile     int64 = 64 << 20
	segmentSize int64 = 32 << 20
)

// work is one unit a transfer worker picks up.
type work struct {
	file    fileTask
	batch   []fileTask
	segment *segment
}

// bigTransfer is one large file split into segments.
type bigTransfer struct {
	task      fileTask
	dest      string
	remaining atomic.Int32
	moved     atomic.Int64
	failed    atomic.Bool
	finished  atomic.Bool
}

type segment struct {
	big       *bigTransfer
	offset, n int64
}

// dispatch turns the scanner's files into work: small files grouped into
// batches, big ones split into segments, the rest passed on as they are.
func (r *runner) dispatch(ctx context.Context, files <-chan fileTask, out chan<- work, workers int) {
	defer close(out)
	bulk := r.bulkReady(ctx)
	ranged := workers > 1 && r.rangedReady()
	if bulk {
		r.job.Note(r.job.t("job.bulk"), "info")
	}

	send := func(w work) bool {
		select {
		case out <- w:
			return true
		case <-ctx.Done():
			return false
		}
	}
	var batch []fileTask
	var size int64
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	flush := func() bool {
		timer.Stop()
		if len(batch) == 0 {
			return true
		}
		w := work{batch: batch}
		batch, size = nil, 0
		return send(w)
	}

	for {
		select {
		case task, ok := <-files:
			if !ok {
				flush()
				return
			}
			switch {
			case bulk && task.size < smallFile:
				batch = append(batch, task)
				size += task.size
				if len(batch) == 1 {
					// A batch also leaves after a short wait, so the workers
					// are not idle while a slow listing trickles files in.
					timer.Reset(batchLinger)
				}
				if len(batch) >= batchFiles || size >= batchBytes {
					if !flush() {
						return
					}
				}
			case ranged && task.size >= bigFile:
				if !r.splitBig(task, send) {
					return
				}
			default:
				if !send(work{file: task}) {
					return
				}
			}
		case <-timer.C:
			if !flush() {
				return
			}
		case <-ctx.Done():
			return
		}
	}
}

// bulkReady: tar batches need both ends able to stream tar, and two
// different sites - one site copies server-side or file by file.
func (r *runner) bulkReady(ctx context.Context) bool {
	if r.job.SourceSite == r.job.TargetSite {
		return false
	}
	src, ok := r.srcMain.(fsx.Archiver)
	if !ok {
		return false
	}
	dst, ok := r.dstMain.(fsx.Archiver)
	return ok && src.ArchiveReady(ctx) && dst.ArchiveReady(ctx)
}

func (r *runner) rangedReady() bool {
	if r.job.SourceSite == r.job.TargetSite {
		return false
	}
	_, src := r.srcMain.(fsx.RandomAccess)
	_, dst := r.dstMain.(fsx.RandomAccess)
	return src && dst
}

// skip counts a file that is not copied.
func (r *runner) skip(task fileTask) {
	job := r.job
	job.mu.Lock()
	job.FilesSkipped++
	job.FilesDone++
	job.BytesDone += task.size
	job.mu.Unlock()
}

func (r *runner) addBytes(n int64) {
	r.job.mu.Lock()
	r.job.BytesDone += n
	r.job.mu.Unlock()
}

// ── tar batches ─────────────────────────────────────────────────────────────

// copyBatch moves many small files through one tar stream. The stream is
// read here and written again under the target names, so conflicts resolve
// exactly as they do file by file. Anything the stream did not deliver is
// then copied the ordinary way, which also reports why it was missing.
func (r *runner) copyBatch(ctx context.Context, tasks []fileTask) error {
	job := r.job
	plan := make(map[string]fileTask, len(tasks))
	paths := make([]string, 0, len(tasks))
	for _, task := range tasks {
		destination, err := r.resolveConflict(r.dstMain, task)
		if err != nil {
			return err
		}
		if destination == "" {
			r.skip(task)
			continue
		}
		task.dst = destination
		plan[fsx.Normalise(task.src)] = task
		paths = append(paths, task.src)
	}
	if len(plan) == 0 {
		return nil
	}

	reader, err := r.srcMain.(fsx.Archiver).TarRead(ctx, paths)
	if err != nil {
		return r.copyEach(ctx, plan)
	}
	defer reader.Close()
	writer, err := r.dstMain.(fsx.Archiver).TarWrite(ctx)
	if err != nil {
		return r.copyEach(ctx, plan)
	}

	tr := tar.NewReader(reader)
	tw := tar.NewWriter(writer)
	buf := make([]byte, 256<<10)
	var (
		current  *fileTask
		readErr  error
		writeErr error
	)
	for readErr == nil && writeErr == nil && ctx.Err() == nil {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			readErr = err
			break
		}
		key := fsx.MemberPath(header.Name)
		task, ok := plan[key]
		if !ok || header.Typeflag != tar.TypeReg {
			continue
		}
		job.mu.Lock()
		job.Current, job.CurrentTotal, job.CurrentBytes = task.src, header.Size, 0
		job.mu.Unlock()

		out := &tar.Header{
			Typeflag: tar.TypeReg,
			Name:     fsx.MemberName(task.dst),
			Size:     header.Size,
			Mode:     header.Mode & 0o777,
			ModTime:  header.ModTime,
			Format:   tar.FormatPAX,
		}
		if writeErr = tw.WriteHeader(out); writeErr != nil {
			break
		}
		current = &task
		var moved int64
		for moved < header.Size {
			n, err := tr.Read(buf[:min(int64(len(buf)), header.Size-moved)])
			if n > 0 {
				if _, err := tw.Write(buf[:n]); err != nil {
					writeErr = err
					break
				}
				moved += int64(n)
				r.addBytes(int64(n))
				job.mu.Lock()
				job.CurrentBytes = moved
				job.mu.Unlock()
			}
			if err != nil {
				if !errors.Is(err, io.EOF) || moved < header.Size {
					readErr = err
					if errors.Is(err, io.EOF) {
						readErr = io.ErrUnexpectedEOF
					}
				}
				break
			}
		}
		if readErr != nil || writeErr != nil {
			r.addBytes(-moved)
			break
		}
		delete(plan, key)
		current = nil
		job.mu.Lock()
		job.FilesDone++
		if moved < task.size {
			job.BytesDone += task.size - moved // the file shrank while queued
		}
		job.mu.Unlock()
	}

	if readErr == nil && writeErr == nil && ctx.Err() == nil {
		if writeErr = tw.Close(); writeErr == nil {
			writeErr = writer.Close()
		}
	} else {
		// Leave the archive unfinished on purpose: the target stops at the
		// last whole file, and the half-written one is removed below.
		_ = reader.Close()
		_ = writer.Close()
	}
	if current != nil {
		_ = r.dstMain.Delete(current.dst, false)
	}
	if ctx.Err() != nil {
		return nil
	}
	if writeErr != nil {
		return fsx.Fail(job.t("fs.upload_reason", map[string]any{"path": r.job.TargetPath, "error": writeErr.Error()}), nil)
	}
	return r.copyEach(ctx, plan)
}

// copyEach copies whatever a batch left behind, one file at a time on lanes
// of its own. The destinations are already resolved.
func (r *runner) copyEach(ctx context.Context, plan map[string]fileTask) error {
	if len(plan) == 0 {
		return nil
	}
	src, err := r.lane(r.job.SourceSite)
	if err != nil {
		return err
	}
	dst, err := r.lane(r.job.TargetSite)
	if err != nil {
		return err
	}
	tasks := make([]fileTask, 0, len(plan))
	for _, task := range plan {
		tasks = append(tasks, task)
	}
	sort.Slice(tasks, func(a, b int) bool { return tasks[a].src < tasks[b].src })
	for _, task := range tasks {
		if ctx.Err() != nil {
			return nil
		}
		if err := r.copyTo(ctx, src, dst, task, task.dst); err != nil {
			return err
		}
	}
	return nil
}

// ── big files in ranges ─────────────────────────────────────────────────────

// splitBig creates the target file and hands out its segments.
func (r *runner) splitBig(task fileTask, send func(work) bool) bool {
	destination, err := r.resolveConflict(r.dstMain, task)
	if err != nil {
		r.fail(err)
		return false
	}
	if destination == "" {
		r.skip(task)
		return true
	}
	w, err := r.dstMain.OpenWrite(destination)
	if err == nil {
		err = w.Close()
	}
	if err != nil {
		r.fail(err)
		return false
	}
	big := &bigTransfer{task: task, dest: destination}
	big.remaining.Store(int32((task.size + segmentSize - 1) / segmentSize))
	r.bigMu.Lock()
	r.bigs = append(r.bigs, big)
	r.bigMu.Unlock()
	for offset := int64(0); offset < task.size; offset += segmentSize {
		if !send(work{segment: &segment{big: big, offset: offset, n: min(segmentSize, task.size-offset)}}) {
			return false
		}
	}
	return true
}

func (r *runner) copySegment(ctx context.Context, src, dst fsx.Driver, seg *segment) error {
	big := seg.big
	if big.failed.Load() {
		return nil
	}
	job := r.job
	job.mu.Lock()
	job.Current, job.CurrentTotal = big.task.src, big.task.size
	job.mu.Unlock()

	in, err := src.(fsx.RandomAccess).OpenReaderAt(big.task.src)
	if err != nil {
		return r.bigFailed(big, err)
	}
	out, err := dst.(fsx.RandomAccess).OpenWriterAt(big.dest)
	if err != nil {
		in.Close()
		return r.bigFailed(big, err)
	}
	// A cancel must interrupt a read or write parked on the network.
	stop := context.AfterFunc(ctx, func() {
		in.Close()
		out.Close()
	})
	defer stop()

	bufp := bufferPool.Get().(*[]byte)
	defer bufferPool.Put(bufp)
	buf := *bufp
	var done int64
	var copyErr error
	for done < seg.n && !big.failed.Load() {
		want := min(int64(len(buf)), seg.n-done)
		n, err := in.ReadAt(buf[:want], seg.offset+done)
		if n > 0 {
			if _, werr := out.WriteAt(buf[:n], seg.offset+done); werr != nil {
				copyErr = werr
				break
			}
			done += int64(n)
			r.addBytes(int64(n))
			moved := big.moved.Add(int64(n))
			job.mu.Lock()
			if job.Current == big.task.src {
				job.CurrentBytes = moved
			}
			job.mu.Unlock()
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				copyErr = err
			}
			break // EOF early: the file shrank
		}
	}
	readErr := in.Close()
	writeErr := out.Close()
	if ctx.Err() != nil {
		return nil
	}
	if copyErr == nil {
		copyErr = writeErr
	}
	if copyErr == nil && readErr != nil && !isBenignClose(readErr) {
		copyErr = readErr
	}
	if copyErr != nil {
		return r.bigFailed(big, copyErr)
	}
	if big.remaining.Add(-1) == 0 {
		big.finished.Store(true)
		job.mu.Lock()
		job.FilesDone++
		if moved := big.moved.Load(); moved < big.task.size {
			job.BytesDone += big.task.size - moved
		}
		job.mu.Unlock()
	}
	return nil
}

func (r *runner) bigFailed(big *bigTransfer, err error) error {
	if !big.failed.CompareAndSwap(false, true) {
		return nil
	}
	r.addBytes(-big.moved.Load())
	_ = r.dstMain.Delete(big.dest, false)
	return fsx.Fail(r.job.t("fs.upload_reason", map[string]any{"path": big.dest, "error": err.Error()}), nil)
}

// cleanupBig removes big files a cancelled or failed job left half-written.
func (r *runner) cleanupBig() {
	r.bigMu.Lock()
	defer r.bigMu.Unlock()
	for _, big := range r.bigs {
		if !big.finished.Load() && big.failed.CompareAndSwap(false, true) {
			_ = r.dstMain.Delete(big.dest, false)
		}
	}
}

// lanes opens a worker's own channels on first use: a worker that only ever
// moves tar batches never needs them, which leaves the server's per-
// connection session limit to the work that does.
type lanes struct {
	r        *runner
	once     sync.Once
	src, dst fsx.Driver
	err      error
}

func (l *lanes) get() (fsx.Driver, fsx.Driver, error) {
	l.once.Do(func() {
		if l.src, l.err = l.r.lane(l.r.job.SourceSite); l.err != nil {
			return
		}
		l.dst, l.err = l.r.lane(l.r.job.TargetSite)
	})
	return l.src, l.dst, l.err
}
