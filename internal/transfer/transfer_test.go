package transfer

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/goragodwiriya/filebridge/internal/config"
	"github.com/goragodwiriya/filebridge/internal/fsx"
	"github.com/goragodwiriya/filebridge/internal/i18n"
	"github.com/goragodwiriya/filebridge/internal/session"
	"github.com/goragodwiriya/filebridge/internal/testsrv"
)

type harness struct {
	m     *Manager
	sites *config.Sites
	pool  *session.Pool
	store *config.Store
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	if err := i18n.Load(os.DirFS("../../frontend/lang")); err != nil {
		t.Fatal(err)
	}
	i18n.Set("en")
	dir := t.TempDir()
	store, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	crypto, err := config.LoadCrypto(store.KeyFile())
	if err != nil {
		t.Fatal(err)
	}
	hostKeys := config.NewHostKeys(store.HostKeysFile())
	sites := config.NewSites(store.SitesFile(), crypto, func() config.Site { return config.Local("") })
	pool := session.New(sites.Find, store.Settings, hostKeys)
	t.Cleanup(pool.Close)
	return &harness{
		m:     NewManager(pool, sites, store.Settings, store.JobsFile(), "tester"),
		sites: sites, pool: pool, store: store,
	}
}

func (h *harness) addSFTP(t *testing.T, srv *testsrv.SSHD, workers int) string {
	t.Helper()
	site, err := h.sites.Save(config.Site{
		Name: "test", Protocol: "sftp", Host: srv.Addr, Port: srv.Port,
		Username: srv.User, Auth: "password", Password: srv.Password,
		Timeout: 10, Workers: workers, Colour: "#6366f1",
	})
	if err != nil {
		t.Fatal(err)
	}
	return site.ID
}

func (h *harness) run(t *testing.T, req Request) map[string]any {
	t.Helper()
	job, err := h.m.Enqueue(req)
	if err != nil {
		t.Fatal(err)
	}
	return h.wait(t, job.ID)
}

func (h *harness) wait(t *testing.T, id string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		for _, job := range h.m.List() {
			if job["id"] == id {
				switch job["status"] {
				case Done, Error, Cancelled:
					return job
				}
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("job %s did not finish", id)
	return nil
}

// makeTree writes a small tree with an empty file, an empty folder, a file
// larger than several chunks and some nesting.
func makeTree(t *testing.T, root string) {
	t.Helper()
	big := make([]byte, 9*ChunkSize/2+12345)
	_, _ = rand.Read(big)
	files := map[string][]byte{
		"a.txt":               []byte("alpha\n"),
		"empty.bin":           {},
		"big.bin":             big,
		"sub/b.txt":           []byte("beta\n"),
		"sub/deeper/c.txt":    []byte("gamma\n"),
		"sub/deeper/ünï.txt":  []byte("unicode name\n"),
		"with space/d e.txt":  []byte("spaces\n"),
		"sub/deeper/more.bin": bytes.Repeat([]byte{7}, 70000),
	}
	for name, content := range files {
		full := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, content, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(root, "emptydir"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// digest maps every file and folder under root to a content hash.
func digest(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if rel == "." {
			return nil
		}
		if d.IsDir() {
			out[filepath.ToSlash(rel)+"/"] = "dir"
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out[filepath.ToSlash(rel)] = fmt.Sprintf("%x", sha256.Sum256(raw))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func sameTree(t *testing.T, want, got string) {
	t.Helper()
	a, b := digest(t, want), digest(t, got)
	if len(a) != len(b) {
		t.Fatalf("tree sizes differ: %d vs %d\nwant %v\ngot  %v", len(a), len(b), a, b)
	}
	for k, v := range a {
		if b[k] != v {
			t.Fatalf("%s differs (%q vs %q)", k, v, b[k])
		}
	}
}

func expectDone(t *testing.T, job map[string]any) {
	t.Helper()
	if job["status"] != Done {
		t.Fatalf("status %v, error %v, log %v", job["status"], job["error"], job["log"])
	}
}

func TestLocalCopyTree(t *testing.T) {
	h := newHarness(t)
	src, dst := t.TempDir(), t.TempDir()
	makeTree(t, filepath.Join(src, "tree"))

	job := h.run(t, Request{
		SourceSite: "local", TargetSite: "local", Paths: []string{fsx.AppPath(filepath.Join(src, "tree"))},
		TargetPath: fsx.AppPath(dst), Mode: "copy", Conflict: "overwrite",
	})
	expectDone(t, job)
	sameTree(t, filepath.Join(src, "tree"), filepath.Join(dst, "tree"))
	if job["filesDone"].(int64) != 8 || job["filesTotal"].(int64) != 8 {
		t.Fatalf("files %v/%v", job["filesDone"], job["filesTotal"])
	}
	if job["bytesDone"] != job["bytesTotal"] {
		t.Fatalf("bytes %v/%v", job["bytesDone"], job["bytesTotal"])
	}
}

func TestConflictPolicies(t *testing.T) {
	h := newHarness(t)
	src, dst := t.TempDir(), t.TempDir()
	write := func(path, text string, age time.Duration) {
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		when := time.Now().Add(-age)
		_ = os.Chtimes(path, when, when)
	}
	write(filepath.Join(src, "old.txt"), "source-old", 2*time.Hour)
	write(filepath.Join(src, "new.txt"), "source-new", 0)
	write(filepath.Join(dst, "old.txt"), "target-old", time.Hour)
	write(filepath.Join(dst, "new.txt"), "target-new", time.Hour)
	paths := []string{fsx.AppPath(filepath.Join(src, "old.txt")), fsx.AppPath(filepath.Join(src, "new.txt"))}
	read := func(name string) string {
		raw, _ := os.ReadFile(filepath.Join(dst, name))
		return string(raw)
	}

	job := h.run(t, Request{SourceSite: "local", TargetSite: "local", Paths: paths, TargetPath: fsx.AppPath(dst), Conflict: "skip"})
	expectDone(t, job)
	if read("old.txt") != "target-old" || read("new.txt") != "target-new" || job["filesSkipped"].(int64) != 2 {
		t.Fatalf("skip touched files: %q %q %v", read("old.txt"), read("new.txt"), job["filesSkipped"])
	}

	job = h.run(t, Request{SourceSite: "local", TargetSite: "local", Paths: paths, TargetPath: fsx.AppPath(dst), Conflict: "newer"})
	expectDone(t, job)
	if read("old.txt") != "target-old" || read("new.txt") != "source-new" {
		t.Fatalf("newer: %q %q", read("old.txt"), read("new.txt"))
	}

	job = h.run(t, Request{SourceSite: "local", TargetSite: "local", Paths: paths, TargetPath: fsx.AppPath(dst), Conflict: "rename"})
	expectDone(t, job)
	if read("old (1).txt") != "source-old" || read("new (1).txt") != "source-new" {
		t.Fatalf("rename: %q %q", read("old (1).txt"), read("new (1).txt"))
	}
}

func TestLocalMoveRenames(t *testing.T) {
	h := newHarness(t)
	root := t.TempDir()
	makeTree(t, filepath.Join(root, "from", "tree"))
	before := digest(t, filepath.Join(root, "from", "tree"))
	job := h.run(t, Request{
		SourceSite: "local", TargetSite: "local", Paths: []string{fsx.AppPath(filepath.Join(root, "from", "tree"))},
		TargetPath: fsx.AppPath(filepath.Join(root, "to")), Mode: "move",
	})
	expectDone(t, job)
	if _, err := os.Stat(filepath.Join(root, "from", "tree")); !os.IsNotExist(err) {
		t.Fatal("source still there after move")
	}
	after := digest(t, filepath.Join(root, "to", "tree"))
	if fmt.Sprint(before) != fmt.Sprint(after) {
		t.Fatal("moved tree differs")
	}
	if !strings.Contains(fmt.Sprint(job["log"]), "renaming") {
		t.Fatalf("expected the rename fast path, log: %v", job["log"])
	}
}

func TestSFTPRoundTrip(t *testing.T) {
	h := newHarness(t)
	srv := testsrv.StartSSHD(t, false)
	site := h.addSFTP(t, srv, 4)
	local, remote, back := t.TempDir(), t.TempDir(), t.TempDir()
	makeTree(t, filepath.Join(local, "tree"))

	// up: local → SFTP
	job := h.run(t, Request{SourceSite: "local", TargetSite: site, Paths: []string{filepath.Join(local, "tree")}, TargetPath: remote})
	expectDone(t, job)
	sameTree(t, filepath.Join(local, "tree"), filepath.Join(remote, "tree"))

	// down: SFTP → local
	job = h.run(t, Request{SourceSite: site, TargetSite: "local", Paths: []string{filepath.Join(remote, "tree")}, TargetPath: back})
	expectDone(t, job)
	sameTree(t, filepath.Join(local, "tree"), filepath.Join(back, "tree"))

	// across: SFTP → same SFTP site, streamed (no exec on this server)
	other := t.TempDir()
	job = h.run(t, Request{SourceSite: site, TargetSite: site, Paths: []string{filepath.Join(remote, "tree")}, TargetPath: other})
	expectDone(t, job)
	sameTree(t, filepath.Join(local, "tree"), filepath.Join(other, "tree"))

	sessions, channels := srv.Counts()
	// One SSH connection for the pool; every lane is a channel on it.
	if sessions != 1 {
		t.Fatalf("expected 1 SSH connection, got %d (channels %d)", sessions, channels)
	}
}

func TestSFTPServerSideCopy(t *testing.T) {
	h := newHarness(t)
	srv := testsrv.StartSSHD(t, true)
	site := h.addSFTP(t, srv, 2)
	root := t.TempDir()
	makeTree(t, filepath.Join(root, "tree"))
	target := filepath.Join(root, "copy")

	job := h.run(t, Request{SourceSite: site, TargetSite: site, Paths: []string{filepath.Join(root, "tree")}, TargetPath: target})
	expectDone(t, job)
	sameTree(t, filepath.Join(root, "tree"), filepath.Join(target, "tree"))
	if !strings.Contains(fmt.Sprint(job["log"]), "Server-side copy completed") {
		t.Fatalf("expected cp -a on the server, log: %v", job["log"])
	}

	// Recursive delete goes through `rm -rf` when exec works.
	err := h.pool.Do(site, func(d fsx.Driver, _ config.Site) error {
		return d.Delete(filepath.Join(target, "tree"), true)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(target, "tree")); !os.IsNotExist(err) {
		t.Fatal("tree survived delete")
	}
}

func TestCancelRemovesPartialFile(t *testing.T) {
	h := newHarness(t)
	srv := testsrv.StartSSHD(t, false)
	site := h.addSFTP(t, srv, 1)
	src, dst := t.TempDir(), t.TempDir()
	big := filepath.Join(src, "huge.bin")
	f, _ := os.Create(big)
	_ = f.Truncate(400 << 20) // sparse: cheap to make, slow enough to cancel
	f.Close()

	job, err := h.m.Enqueue(Request{SourceSite: "local", TargetSite: site, Paths: []string{big}, TargetPath: dst})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		var done int64
		for _, j := range h.m.List() {
			if j["id"] == job.ID {
				done = j["bytesDone"].(int64)
			}
		}
		if done > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := h.m.Cancel(job.ID); err != nil {
		t.Fatal(err)
	}
	final := h.wait(t, job.ID)
	if final["status"] != Cancelled {
		t.Fatalf("status %v (%v)", final["status"], final["error"])
	}
	if _, err := os.Stat(filepath.Join(dst, "huge.bin")); !os.IsNotExist(err) {
		t.Fatal("a cancelled copy left a partial file")
	}
}

func TestIntoItselfRefused(t *testing.T) {
	h := newHarness(t)
	root := t.TempDir()
	_, err := h.m.Enqueue(Request{SourceSite: "local", TargetSite: "local", Paths: []string{root}, TargetPath: filepath.Join(root, "inside")})
	if err == nil {
		t.Fatal("copy into itself was accepted")
	}
}

func TestHostKeyChangeRefused(t *testing.T) {
	h := newHarness(t)
	srv := testsrv.StartSSHD(t, false)
	site := h.addSFTP(t, srv, 1)
	if _, _, err := h.pool.Get(site); err != nil {
		t.Fatal(err)
	}
	h.pool.Drop(site)
	// Tamper with the pinned key: the next connection must refuse.
	keys := config.NewHostKeys(h.store.HostKeysFile())
	keys.Forget(srv.Addr, srv.Port)
	keys.Verify(srv.Addr, srv.Port, "SHA256:not-the-real-key")
	_, _, err := h.pool.Get(site)
	if err == nil || !strings.Contains(err.Error(), "HOST KEY CHANGED") {
		t.Fatalf("expected a host key error, got %v", err)
	}
}

func TestPoolReconnects(t *testing.T) {
	h := newHarness(t)
	srv := testsrv.StartSSHD(t, false)
	site := h.addSFTP(t, srv, 1)
	dir := t.TempDir()
	list := func() error {
		return h.pool.Do(site, func(d fsx.Driver, _ config.Site) error {
			_, err := d.List(context.Background(), dir)
			return err
		})
	}
	if err := list(); err != nil {
		t.Fatal(err)
	}
	// Kill the connection underneath the pool.
	d, _, _ := h.pool.Get(site)
	_ = d.(*fsx.SFTP).Close()
	if err := list(); err != nil {
		t.Fatalf("pool did not reconnect: %v", err)
	}
}
