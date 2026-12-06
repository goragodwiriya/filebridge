package transfer

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/goragodwiriya/filebridge/internal/config"
	"github.com/goragodwiriya/filebridge/internal/fsx"
	"github.com/goragodwiriya/filebridge/internal/i18n"
	"github.com/goragodwiriya/filebridge/internal/session"
)

// Manager owns every job of this run (and the history of earlier ones).
type Manager struct {
	pool     *session.Pool
	sites    *config.Sites
	settings func() config.Settings
	file     string
	user     string
	onChange func()

	mu   sync.Mutex
	jobs map[string]*Job
}

// NewManager loads the saved history. Jobs a previous run left unfinished
// are closed as errors - the process that ran them is gone.
func NewManager(pool *session.Pool, sites *config.Sites, settings func() config.Settings, file, user string) *Manager {
	m := &Manager{pool: pool, sites: sites, settings: settings, file: file, user: user, jobs: map[string]*Job{}}
	if raw, err := os.ReadFile(file); err == nil {
		var saved []*Job
		if json.Unmarshal(raw, &saved) == nil {
			for _, job := range saved {
				if !job.Finished() {
					job.Status = Error
					job.Error = job.t("desktop.job_interrupted")
					job.Current = ""
					job.FinishedAt = time.Now().Unix()
				}
				m.jobs[job.ID] = job
			}
		}
	}
	return m
}

// OnChange registers a callback fired when a job changes state.
func (m *Manager) OnChange(fn func()) { m.onChange = fn }

// Request is what transfer.enqueue receives.
type Request struct {
	SourceSite string   `json:"sourceSite"`
	TargetSite string   `json:"targetSite"`
	Paths      []string `json:"paths"`
	SourceBase string   `json:"sourceBase"`
	TargetPath string   `json:"targetPath"`
	Mode       string   `json:"mode"`
	Conflict   string   `json:"conflict"`
}

// Enqueue validates a request and starts it.
func (m *Manager) Enqueue(req Request) (*Job, error) {
	source, err := m.sites.Find(req.SourceSite)
	if err != nil {
		return nil, err
	}
	target, err := m.sites.Find(req.TargetSite)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, p := range req.Paths {
		if strings.TrimSpace(p) != "" {
			paths = append(paths, fsx.Normalise(p))
		}
	}
	if len(paths) == 0 {
		return nil, errors.New(i18n.T("err.nothing_to_move"))
	}
	targetPath := fsx.Normalise(req.TargetPath)
	mode := "copy"
	if req.Mode == "move" {
		mode = "move"
	}
	conflict := "overwrite"
	switch req.Conflict {
	case "skip", "rename", "newer":
		conflict = req.Conflict
	}
	if source.ID == target.ID {
		for _, p := range paths {
			if fsx.Contains(p, targetPath) {
				return nil, errors.New(i18n.T("err.into_itself", map[string]any{"name": fsx.Name(p)}))
			}
			if fsx.Parent(p) == targetPath && conflict != "rename" {
				return nil, errors.New(i18n.T("err.same_folder"))
			}
		}
	}
	base := req.SourceBase
	if base == "" {
		base = fsx.Parent(paths[0])
	}
	job := &Job{
		ID: newID(), User: m.user, Mode: mode, Conflict: conflict,
		SourceSite: source.ID, SourceSiteName: source.Name, SourcePaths: paths,
		SourceBase: fsx.Normalise(base), TargetSite: target.ID, TargetSiteName: target.Name,
		TargetPath: targetPath, Status: Queued, Spawned: true, Lang: i18n.Code(),
		CreatedAt: time.Now().Unix(), Log: []LogLine{},
	}
	ctx, cancel := context.WithCancel(context.Background())
	job.cancel = cancel
	m.mu.Lock()
	m.jobs[job.ID] = job
	m.mu.Unlock()
	m.save()
	go m.run(ctx, job, source, target)
	return job, nil
}

// Retry queues a finished job again.
func (m *Manager) Retry(id string) (*Job, error) {
	old, err := m.get(id)
	if err != nil {
		return nil, err
	}
	old.mu.Lock()
	req := Request{
		SourceSite: old.SourceSite, TargetSite: old.TargetSite, Paths: old.SourcePaths,
		SourceBase: old.SourceBase, TargetPath: old.TargetPath, Mode: old.Mode, Conflict: old.Conflict,
	}
	old.mu.Unlock()
	return m.Enqueue(req)
}

// Cancel stops a running job.
func (m *Manager) Cancel(id string) error {
	job, err := m.get(id)
	if err != nil {
		return err
	}
	if job.cancel != nil {
		job.cancel()
	}
	return nil
}

// List returns the newest jobs first, pruning old history.
func (m *Manager) List() []map[string]any {
	retention := int64(m.settings().JobRetention)
	now := time.Now().Unix()
	m.mu.Lock()
	jobs := make([]*Job, 0, len(m.jobs))
	for id, job := range m.jobs {
		job.mu.Lock()
		expired := job.Finished() && retention > 0 && job.FinishedAt > 0 && now-job.FinishedAt > retention
		job.mu.Unlock()
		if expired {
			delete(m.jobs, id)
			continue
		}
		jobs = append(jobs, job)
	}
	m.mu.Unlock()
	sort.Slice(jobs, func(a, b int) bool { return jobs[a].CreatedAt > jobs[b].CreatedAt })
	if len(jobs) > 50 {
		jobs = jobs[:50]
	}
	out := make([]map[string]any, len(jobs))
	for i, job := range jobs {
		out[i] = job.Client()
	}
	return out
}

// Clear drops finished jobs.
func (m *Manager) Clear() int {
	m.mu.Lock()
	count := 0
	for id, job := range m.jobs {
		job.mu.Lock()
		finished := job.Finished()
		job.mu.Unlock()
		if finished {
			delete(m.jobs, id)
			count++
		}
	}
	m.mu.Unlock()
	m.save()
	return count
}

// Active counts jobs still moving.
func (m *Manager) Active() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, job := range m.jobs {
		job.mu.Lock()
		if !job.Finished() {
			n++
		}
		job.mu.Unlock()
	}
	return n
}

// Shutdown cancels everything still running and saves the history.
func (m *Manager) Shutdown() {
	m.mu.Lock()
	for _, job := range m.jobs {
		if job.cancel != nil {
			job.cancel()
		}
	}
	m.mu.Unlock()
	m.save()
}

func (m *Manager) get(id string) (*Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	job, ok := m.jobs[id]
	if !ok {
		return nil, errors.New(i18n.T("err.unknown_job", map[string]any{"id": id}))
	}
	return job, nil
}

var saveMu sync.Mutex

func (m *Manager) save() {
	m.mu.Lock()
	jobs := make([]*Job, 0, len(m.jobs))
	for _, job := range m.jobs {
		jobs = append(jobs, job)
	}
	m.mu.Unlock()
	snapshot := make([]json.RawMessage, 0, len(jobs))
	for _, job := range jobs {
		job.mu.Lock()
		raw, err := json.Marshal(job)
		job.mu.Unlock()
		if err == nil {
			snapshot = append(snapshot, raw)
		}
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		return
	}
	saveMu.Lock()
	defer saveMu.Unlock()
	_ = config.WriteFileAtomic(m.file, raw, 0o600)
	if m.onChange != nil {
		m.onChange()
	}
}

func newID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// ── running ─────────────────────────────────────────────────────────────────

type fileTask struct {
	src, dst    string
	size, mtime int64
}

// run is one job from start to finish.
func (m *Manager) run(ctx context.Context, job *Job, source, target config.Site) {
	r := &runner{m: m, job: job, ctx: ctx, source: source, target: target}
	err := r.execute()

	job.mu.Lock()
	job.Current, job.CurrentBytes, job.CurrentTotal = "", 0, 0
	job.FinishedAt = time.Now().Unix()
	switch {
	case ctx.Err() != nil:
		job.Status = Cancelled
		job.note(job.t("job.cancelled"), "warn")
	case err != nil:
		job.Status = Error
		job.Error = err.Error()
		job.note(err.Error(), "error")
	default:
		job.Status = Done
		skipped := ""
		if job.FilesSkipped > 0 {
			skipped = job.t("job.finished_skip", map[string]any{"count": job.FilesSkipped})
		}
		job.note(job.t("job.finished", map[string]any{
			"files":   job.t("count.files", map[string]any{"count": job.FilesDone}),
			"bytes":   humanBytes(job.BytesDone),
			"skipped": skipped,
		}), "info")
	}
	job.Speed, job.Eta = 0, 0
	job.mu.Unlock()
	job.cancel()
	m.save()
}

type runner struct {
	m              *Manager
	job            *Job
	ctx            context.Context
	source, target config.Site

	srcMain, dstMain fsx.Driver
	laneMu           sync.Mutex
	lanes            []fsx.Driver

	bigMu sync.Mutex
	bigs  []*bigTransfer

	scanDone chan struct{}
	failOnce sync.Once
	failure  error
	stopAll  context.CancelFunc

	dirMu     sync.Mutex
	dirCache  map[string]map[string]*fsx.Entry
	reserved  map[string]bool
	windowEnd int64
}

func (r *runner) fail(err error) {
	if err == nil {
		return
	}
	r.failOnce.Do(func() {
		r.failure = err
		r.stopAll()
	})
}

func (r *runner) execute() error {
	job := r.job
	job.mu.Lock()
	job.Status = Scanning
	job.StartedAt = time.Now().Unix()
	job.mu.Unlock()
	r.m.save()

	defer func() {
		r.laneMu.Lock()
		defer r.laneMu.Unlock()
		for _, lane := range r.lanes {
			_ = lane.Close()
		}
	}()

	var err error
	r.srcMain, _, err = r.m.pool.Lane(job.SourceSite)
	if err != nil {
		return err
	}
	r.lanes = append(r.lanes, r.srcMain)
	r.dstMain = r.srcMain
	if job.TargetSite != job.SourceSite {
		if r.dstMain, _, err = r.m.pool.Lane(job.TargetSite); err != nil {
			return err
		}
		r.lanes = append(r.lanes, r.dstMain)
	}

	if done, err := r.trySameSite(); done || err != nil {
		return err
	}

	ctx, stop := context.WithCancel(r.ctx)
	defer stop()
	r.stopAll = stop
	r.dirCache = map[string]map[string]*fsx.Entry{}
	r.reserved = map[string]bool{}

	if err := r.dstMain.Mkdir(job.TargetPath); err != nil {
		return err
	}

	workers := r.workerCount()
	files := make(chan fileTask, 4096)
	r.scanDone = make(chan struct{})

	// Speed and ETA, refreshed twice a second.
	go r.meter(ctx)

	// Scan and copy at the same time: the first file starts moving while the
	// rest of the tree is still being listed.
	go func() {
		defer close(r.scanDone)
		defer close(files)
		if err := r.scan(ctx, files); err != nil {
			r.fail(err)
		}
	}()

	// Small files are grouped into tar batches and big ones split into
	// ranges, where both ends allow it (bulk.go).
	jobs := make(chan work, workers*2)
	go r.dispatch(ctx, files, jobs, workers)

	// Every worker gets lanes of its own, separate from the scanner's: an FTP
	// connection is busy for the whole of a download, and reading and writing
	// one file on the same FTP site needs two connections, not one.
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			own := &lanes{r: r}
			for w := range jobs {
				if ctx.Err() != nil {
					continue // drain so the dispatcher can finish
				}
				if err := r.do(ctx, own, w); err != nil {
					r.fail(err)
				}
			}
		}()
	}
	wg.Wait()
	<-r.scanDone
	if r.failure != nil || r.ctx.Err() != nil {
		r.cleanupBig()
	}

	if r.failure != nil {
		return r.failure
	}
	if r.ctx.Err() != nil {
		return context.Canceled
	}
	if job.Mode == "move" {
		r.removeSources()
	}
	return nil
}

// do runs one unit of work.
func (r *runner) do(ctx context.Context, own *lanes, w work) error {
	if w.batch != nil {
		return r.copyBatch(ctx, w.batch)
	}
	src, dst, err := own.get()
	if err != nil {
		return err
	}
	if w.segment != nil {
		return r.copySegment(ctx, src, dst, w.segment)
	}
	return r.copyOne(ctx, src, dst, w.file)
}

// lane opens one more lane on a site; the runner closes it at the end.
func (r *runner) lane(siteID string) (fsx.Driver, error) {
	lane, _, err := r.m.pool.Lane(siteID)
	if err != nil {
		return nil, err
	}
	r.laneMu.Lock()
	r.lanes = append(r.lanes, lane)
	r.laneMu.Unlock()
	return lane, nil
}

// workerCount: both ends have a say and the smaller wins.
// SFTP lanes are channels on one connection, so the default is generous; an
// FTP lane is a whole new login, so an FTP site left at 0 gets one.
func (r *runner) workerCount() int {
	fallback := r.m.settings().TransferWorkers
	limit := func(site config.Site) int {
		if site.Workers > 0 {
			return site.Workers
		}
		if site.Protocol == "ftp" || site.Protocol == "ftps" {
			return 1
		}
		return fallback
	}
	return max(1, min(limit(r.source), limit(r.target), 16))
}

// trySameSite handles a job whose both ends are the same site without moving
// a byte through this machine: a rename for a move, a server-side cp for a
// copy over SSH.
func (r *runner) trySameSite() (bool, error) {
	job := r.job
	if job.SourceSite != job.TargetSite {
		return false, nil
	}
	driver := r.srcMain

	if job.Mode == "move" {
		var moved []string
		for _, p := range job.SourcePaths {
			destination := fsx.Join(job.TargetPath, fsx.Name(p))
			existing, err := driver.Stat(destination)
			if err != nil || existing != nil {
				break
			}
			if err := driver.Mkdir(job.TargetPath); err != nil {
				break
			}
			if err := driver.Rename(p, destination); err != nil {
				break
			}
			moved = append(moved, p)
		}
		if len(moved) == len(job.SourcePaths) {
			job.mu.Lock()
			job.FilesDone = int64(len(moved))
			job.FilesTotal = job.FilesDone
			job.note(job.t("desktop.job_renamed", map[string]any{"count": len(moved)}), "info")
			job.mu.Unlock()
			return true, nil
		}
		if len(moved) > 0 {
			// Part of the selection is already where it should be; stream the rest.
			job.mu.Lock()
			job.SourcePaths = job.SourcePaths[len(moved):]
			job.FilesDone = int64(len(moved))
			job.FilesTotal = job.FilesDone
			job.mu.Unlock()
		}
	}

	exec, ok := driver.(fsx.Execer)
	if !ok || !driver.Capabilities().Exec || job.Conflict != "overwrite" {
		return false, nil
	}
	command := "cp -a"
	if job.Mode == "move" {
		command = "mv -f"
	}
	parts := make([]string, len(job.SourcePaths))
	for i, p := range job.SourcePaths {
		parts[i] = fsx.ShellQuote(p)
	}
	script := fmt.Sprintf("mkdir -p %s && %s %s %s && echo FB_OK",
		fsx.ShellQuote(job.TargetPath), command, strings.Join(parts, " "),
		fsx.ShellQuote(strings.TrimRight(job.TargetPath, "/")+"/"))
	job.Note(job.t("job.same_host"), "info")
	if _, err := exec.Exec(r.ctx, script); err != nil {
		if r.ctx.Err() != nil {
			return true, context.Canceled
		}
		job.Note(job.t("job.no_server_side"), "warn")
		return false, nil
	}
	modeKey := "job.mode_copy"
	if job.Mode == "move" {
		modeKey = "job.mode_move"
	}
	job.mu.Lock()
	job.FilesDone += int64(len(job.SourcePaths))
	job.FilesTotal = job.FilesDone
	job.note(job.t("job.server_side_ok", map[string]any{"mode": job.t(modeKey)}), "info")
	job.mu.Unlock()
	return true, nil
}

// scan walks the selection with several listers at once and feeds files to
// the workers as they are found. A directory is created on the target before
// any of its files is handed out, so workers never race their own parents.
func (r *runner) scan(ctx context.Context, files chan<- fileTask) error {
	job := r.job
	type dirTask struct{ src, dst string }
	var (
		mu      sync.Mutex
		cond    = sync.NewCond(&mu)
		queue   []dirTask
		pending int
		scanErr error
	)
	push := func(t dirTask) {
		mu.Lock()
		queue = append(queue, t)
		pending++
		mu.Unlock()
		cond.Signal()
	}
	emit := func(t fileTask) bool {
		job.mu.Lock()
		job.FilesTotal++
		job.BytesTotal += t.size
		job.mu.Unlock()
		select {
		case files <- t:
			return true
		case <-ctx.Done():
			return false
		}
	}

	for _, p := range job.SourcePaths {
		if ctx.Err() != nil {
			return nil
		}
		entry, err := r.srcMain.Stat(p)
		if err != nil {
			return err
		}
		if entry == nil {
			job.Note(job.t("job.not_found", map[string]any{"path": p}), "warn")
			continue
		}
		destination := fsx.Join(job.TargetPath, entry.Name)
		if entry.IsDir() {
			push(dirTask{p, destination})
		} else if !emit(fileTask{p, destination, entry.Size, entry.Mtime}) {
			return nil
		}
	}

	listers := 1
	if _, ok := r.srcMain.(*fsx.SFTP); ok {
		listers = 8 // requests pipeline on one channel; listing is latency-bound
	}
	var wg sync.WaitGroup
	for i := 0; i < listers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				mu.Lock()
				for len(queue) == 0 && pending > 0 && ctx.Err() == nil {
					cond.Wait()
				}
				if len(queue) == 0 || ctx.Err() != nil {
					mu.Unlock()
					cond.Broadcast()
					return
				}
				task := queue[len(queue)-1]
				queue = queue[:len(queue)-1]
				mu.Unlock()

				err := r.dstMain.Mkdir(task.dst)
				var entries []fsx.Entry
				if err == nil {
					entries, err = r.srcMain.List(ctx, task.src)
				}
				if err == nil {
					sort.Slice(entries, func(a, b int) bool { return entries[a].Name < entries[b].Name })
					for _, e := range entries {
						destination := fsx.Join(task.dst, e.Name)
						if e.IsDir() {
							push(dirTask{e.Path, destination})
						} else if !emit(fileTask{e.Path, destination, e.Size, e.Mtime}) {
							break
						}
					}
				}

				mu.Lock()
				if err != nil && scanErr == nil && ctx.Err() == nil {
					scanErr = err
					r.fail(err)
				}
				pending--
				mu.Unlock()
				cond.Broadcast()
			}
		}()
	}
	// Wake the listers if the job is cancelled while they wait.
	go func() {
		<-ctx.Done()
		cond.Broadcast()
	}()
	wg.Wait()

	if scanErr == nil && ctx.Err() == nil {
		job.mu.Lock()
		job.Status = Running
		job.note(job.t("job.planned", map[string]any{
			"files": job.t("count.files", map[string]any{"count": job.FilesTotal}),
			"bytes": humanBytes(job.BytesTotal),
		}), "info")
		job.mu.Unlock()
		r.m.save()
	}
	return scanErr
}

// copyOne moves a single file.
func (r *runner) copyOne(ctx context.Context, src, dst fsx.Driver, task fileTask) error {
	job := r.job
	destination, err := r.resolveConflict(dst, task)
	if err != nil {
		return err
	}
	if destination != "" && destination == task.src && job.SourceSite == job.TargetSite {
		job.Note(job.t("job.same_file", map[string]any{"path": task.src}), "warn")
		destination = ""
	}
	if destination == "" {
		r.skip(task)
		return nil
	}
	return r.copyTo(ctx, src, dst, task, destination)
}

// copyTo streams one file to a destination already cleared of conflicts.
func (r *runner) copyTo(ctx context.Context, src, dst fsx.Driver, task fileTask, destination string) error {
	job := r.job
	job.mu.Lock()
	job.Current, job.CurrentTotal, job.CurrentBytes = task.src, task.size, 0
	job.mu.Unlock()

	reader, err := src.OpenRead(task.src)
	if err != nil {
		return err
	}
	writer, err := dst.OpenWrite(destination)
	if err != nil {
		reader.Close()
		return err
	}

	// A cancel must interrupt a read or write that is parked on the network.
	finished := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			reader.Close()
			writer.Close()
		case <-finished:
		}
	}()

	var moved int64
	_, copyErr := copyStream(ctx, writer, reader, func(n int64) bool {
		moved += n
		job.mu.Lock()
		job.BytesDone += n
		if job.Current == task.src {
			job.CurrentBytes = moved
		}
		job.mu.Unlock()
		return ctx.Err() == nil
	})
	close(finished)
	readErr := reader.Close()
	writeErr := writer.Close()

	if copyErr == nil && writeErr != nil && !errors.Is(writeErr, os.ErrClosed) {
		copyErr = writeErr
	}
	if copyErr == nil && readErr != nil && !errors.Is(readErr, os.ErrClosed) && !isBenignClose(readErr) {
		copyErr = readErr
	}
	if copyErr != nil || ctx.Err() != nil {
		// Never leave half a file behind looking like a whole one.
		_ = dst.Delete(destination, false)
		job.mu.Lock()
		job.BytesDone -= moved
		job.mu.Unlock()
		if ctx.Err() != nil {
			return nil
		}
		return fsx.Fail(job.t("fs.upload_reason", map[string]any{"path": destination, "error": copyErr.Error()}), nil)
	}

	job.mu.Lock()
	job.FilesDone++
	if moved < task.size {
		job.BytesDone += task.size - moved // the file shrank while queued
	}
	job.mu.Unlock()
	return nil
}

// isBenignClose ignores the reply an FTP server gives a download that was
// read to the end but closed before its final status line arrived.
func isBenignClose(err error) bool {
	return errors.Is(err, io.EOF)
}

// resolveConflict returns where task should be written, or "" to skip it.
// The target folder is listed once and remembered, rather than asked about
// file by file - over FTP a stat is a whole directory listing.
func (r *runner) resolveConflict(dst fsx.Driver, task fileTask) (string, error) {
	job := r.job
	if job.Conflict == "overwrite" {
		return task.dst, nil
	}
	dir, name := fsx.Parent(task.dst), fsx.Name(task.dst)

	r.dirMu.Lock()
	defer r.dirMu.Unlock()
	listing, ok := r.dirCache[dir]
	if !ok {
		entries, err := dst.List(r.ctx, dir)
		if err != nil {
			if fsx.IsConnError(err) {
				return "", err
			}
			entries = nil
		}
		listing = make(map[string]*fsx.Entry, len(entries))
		for i := range entries {
			listing[entries[i].Name] = &entries[i]
		}
		r.dirCache[dir] = listing
	}
	existing := listing[name]
	if existing == nil && !r.reserved[task.dst] {
		r.reserved[task.dst] = true
		return task.dst, nil
	}
	switch job.Conflict {
	case "skip":
		return "", nil
	case "newer":
		if existing != nil && task.mtime > existing.Mtime {
			return task.dst, nil
		}
		return "", nil
	case "rename":
		for i := 1; i < 1000; i++ {
			candidate := fsx.WithSuffix(name, fmt.Sprintf(" (%d)", i))
			full := fsx.Join(dir, candidate)
			if listing[candidate] == nil && !r.reserved[full] {
				r.reserved[full] = true
				return full, nil
			}
		}
		return fsx.Join(dir, fsx.WithSuffix(name, fmt.Sprintf("-%d", time.Now().Unix()))), nil
	}
	return task.dst, nil
}

func (r *runner) removeSources() {
	job := r.job
	for _, p := range job.SourcePaths {
		entry, err := r.srcMain.Stat(p)
		if err == nil && entry != nil {
			err = r.srcMain.Delete(p, entry.IsDir() && entry.Type != "link")
		}
		if err != nil {
			job.Note(job.t("job.remove_failed", map[string]any{"path": p, "error": err.Error()}), "warn")
		}
	}
}

// meter keeps a rolling speed figure and an ETA.
func (r *runner) meter(ctx context.Context) {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	job := r.job
	last, lastAt := int64(0), time.Now()
	job.mu.Lock()
	last = job.BytesDone
	job.mu.Unlock()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			job.mu.Lock()
			delta := float64(job.BytesDone - last)
			elapsed := now.Sub(lastAt).Seconds()
			if elapsed > 0 {
				instant := delta / elapsed
				if instant < 0 {
					instant = 0
				}
				if job.Speed == 0 {
					job.Speed = instant
				} else {
					job.Speed = job.Speed*0.7 + instant*0.3
				}
			}
			last, lastAt = job.BytesDone, now
			if job.Speed > 1 {
				job.Eta = int64(float64(max(0, job.BytesTotal-job.BytesDone)) / job.Speed)
			} else {
				job.Eta = 0
			}
			job.mu.Unlock()
		}
	}
}

func humanBytes(n int64) string {
	units := []string{"B", "KB", "MB", "GB", "TB", "PB"}
	value := float64(n)
	i := 0
	for value >= 1024 && i < len(units)-1 {
		value /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d B", n)
	}
	return fmt.Sprintf("%.2f %s", value, units[i])
}
