package transfer

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/goragodwiriya/filebridge/internal/testsrv"
)

// manySmall writes count small files spread over a few folders.
func manySmall(t testing.TB, root string, count int) {
	t.Helper()
	for i := 0; i < count; i++ {
		dir := filepath.Join(root, fmt.Sprintf("d%02d", i%7))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		content := bytes.Repeat([]byte{byte(i)}, 100+i*13)
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%04d.txt", i)), content, 0o640); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(filepath.Join(root, "d00", "f0000.txt"), 0o750); err != nil {
		t.Fatal(err)
	}
}

// shrink lowers the batch and segment thresholds for one test.
func shrink(t *testing.T) {
	small, files, big, seg := smallFile, batchFiles, bigFile, segmentSize
	smallFile, batchFiles, bigFile, segmentSize = 64<<10, 50, 3<<20, 1<<20
	t.Cleanup(func() { smallFile, batchFiles, bigFile, segmentSize = small, files, big, seg })
}

func TestTarBatchesBothWays(t *testing.T) {
	shrink(t)
	h := newHarness(t)
	srv := testsrv.StartSSHD(t, true)
	site := h.addSFTP(t, srv, 4)
	local, remote, back := t.TempDir(), t.TempDir(), t.TempDir()
	tree := filepath.Join(local, "tree")
	makeTree(t, tree)
	manySmall(t, filepath.Join(tree, "many"), 230)

	job := h.run(t, Request{SourceSite: "local", TargetSite: site, Paths: []string{tree}, TargetPath: remote})
	expectDone(t, job)
	sameTree(t, tree, filepath.Join(remote, "tree"))
	if srv.Ran("tar -xf") == 0 {
		t.Fatal("upload did not use tar")
	}
	info, err := os.Stat(filepath.Join(remote, "tree", "many", "d00", "f0000.txt"))
	if err != nil || info.Mode().Perm() != 0o750 {
		t.Fatalf("mode not kept: %v %v", info.Mode(), err)
	}

	job = h.run(t, Request{SourceSite: site, TargetSite: "local", Paths: []string{filepath.Join(remote, "tree")}, TargetPath: back})
	expectDone(t, job)
	sameTree(t, tree, filepath.Join(back, "tree"))
	if srv.Ran("tar -cf") == 0 {
		t.Fatal("download did not use tar")
	}
	if got := job["filesDone"]; fmt.Sprint(got) != fmt.Sprint(job["filesTotal"]) {
		t.Fatalf("files %v of %v", got, job["filesTotal"])
	}
}

// Two different servers: the stream is read from one and written to the
// other, renamed on the way.
func TestTarRelayBetweenServers(t *testing.T) {
	shrink(t)
	h := newHarness(t)
	one := h.addSFTP(t, testsrv.StartSSHD(t, true), 4)
	two := h.addSFTP(t, testsrv.StartSSHD(t, true), 4)
	local, a, b := t.TempDir(), t.TempDir(), t.TempDir()
	tree := filepath.Join(local, "tree")
	manySmall(t, tree, 120)
	if err := os.WriteFile(filepath.Join(tree, "solo.txt"), []byte("first"), 0o644); err != nil {
		t.Fatal(err)
	}
	expectDone(t, h.run(t, Request{SourceSite: "local", TargetSite: one, Paths: []string{tree}, TargetPath: a}))

	// The target already has tree/solo.txt: "rename" must keep both.
	if err := os.MkdirAll(filepath.Join(b, "tree"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(b, "tree", "solo.txt"), []byte("existing"), 0o644); err != nil {
		t.Fatal(err)
	}
	job := h.run(t, Request{SourceSite: one, TargetSite: two, Paths: []string{filepath.Join(a, "tree")}, TargetPath: b, Conflict: "rename"})
	expectDone(t, job)
	if raw, _ := os.ReadFile(filepath.Join(b, "tree", "solo.txt")); string(raw) != "existing" {
		t.Fatalf("existing file overwritten: %q", raw)
	}
	if raw, _ := os.ReadFile(filepath.Join(b, "tree", "solo (1).txt")); string(raw) != "first" {
		t.Fatalf("renamed copy: %q", raw)
	}
	_ = os.Remove(filepath.Join(b, "tree", "solo.txt"))
	_ = os.Rename(filepath.Join(b, "tree", "solo (1).txt"), filepath.Join(b, "tree", "solo.txt"))
	sameTree(t, tree, filepath.Join(b, "tree"))

	// "skip" leaves every existing file alone and copies nothing.
	job = h.run(t, Request{SourceSite: one, TargetSite: two, Paths: []string{filepath.Join(a, "tree")}, TargetPath: b, Conflict: "skip"})
	expectDone(t, job)
	if fmt.Sprint(job["filesSkipped"]) != "121" {
		t.Fatalf("skipped %v", job["filesSkipped"])
	}
}

// A file the stream cannot deliver falls back to the ordinary copy, which
// reports why.
func TestTarBatchFallsBack(t *testing.T) {
	shrink(t)
	h := newHarness(t)
	srv := testsrv.StartSSHD(t, true)
	site := h.addSFTP(t, srv, 2)
	remote, back := t.TempDir(), t.TempDir()
	manySmall(t, filepath.Join(remote, "tree"), 40)
	locked := filepath.Join(remote, "tree", "d01", "f0001.txt")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o644) })
	if os.Getuid() == 0 {
		t.Skip("root reads anything")
	}
	job := h.run(t, Request{SourceSite: site, TargetSite: "local", Paths: []string{filepath.Join(remote, "tree")}, TargetPath: back})
	if job["status"] != Error {
		t.Fatalf("status %v", job["status"])
	}
	if _, err := os.Stat(filepath.Join(back, "tree", "d00", "f0000.txt")); err != nil {
		t.Fatal("readable files were not copied")
	}
}

func TestBigFileInSegments(t *testing.T) {
	shrink(t)
	h := newHarness(t)
	srv := testsrv.StartSSHD(t, true)
	site := h.addSFTP(t, srv, 4)
	local, remote, back := t.TempDir(), t.TempDir(), t.TempDir()
	tree := filepath.Join(local, "tree")
	if err := os.MkdirAll(tree, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, size := range map[string]int{"exact.bin": 4 << 20, "odd.bin": 7<<20 + 4321, "edge.bin": 3 << 20} {
		data := make([]byte, size)
		_, _ = rand.Read(data)
		if err := os.WriteFile(filepath.Join(tree, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	expectDone(t, h.run(t, Request{SourceSite: "local", TargetSite: site, Paths: []string{tree}, TargetPath: remote}))
	sameTree(t, tree, filepath.Join(remote, "tree"))
	expectDone(t, h.run(t, Request{SourceSite: site, TargetSite: "local", Paths: []string{filepath.Join(remote, "tree")}, TargetPath: back}))
	sameTree(t, tree, filepath.Join(back, "tree"))
}

func TestCancelSegmentedRemovesFile(t *testing.T) {
	shrink(t)
	h := newHarness(t)
	srv := testsrv.StartSSHD(t, true)
	srv.SetLatency(20 * time.Millisecond)
	site := h.addSFTP(t, srv, 4)
	local, remote := t.TempDir(), t.TempDir()
	data := make([]byte, 64<<20)
	if err := os.WriteFile(filepath.Join(local, "huge.bin"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	job, err := h.m.Enqueue(Request{SourceSite: "local", TargetSite: site, Paths: []string{filepath.Join(local, "huge.bin")}, TargetPath: remote})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200; i++ {
		if _, err := os.Stat(filepath.Join(remote, "huge.bin")); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := h.m.Cancel(job.ID); err != nil {
		t.Fatal(err)
	}
	final := h.wait(t, job.ID)
	if final["status"] != Cancelled {
		t.Fatalf("status %v", final["status"])
	}
	if _, err := os.Stat(filepath.Join(remote, "huge.bin")); !os.IsNotExist(err) {
		t.Fatal("partial file left behind")
	}
}

// TestSpeedComparison measures the old file-by-file path against tar
// batches and ranged big files over a link with 30 ms of latency.
//
//	FB_BENCH=1 go test ./internal/transfer -run SpeedComparison -v
func TestSpeedComparison(t *testing.T) {
	if os.Getenv("FB_BENCH") == "" {
		t.Skip("set FB_BENCH=1")
	}
	local := t.TempDir()
	smallTree := filepath.Join(local, "small")
	manySmall(t, smallTree, 2000)
	bigTree := filepath.Join(local, "big")
	if err := os.MkdirAll(bigTree, 0o755); err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 256<<20)
	_, _ = rand.Read(data)
	if err := os.WriteFile(filepath.Join(bigTree, "big.bin"), data, 0o644); err != nil {
		t.Fatal(err)
	}

	measure := func(name string, oldWay bool, src string, upload bool) {
		small, big := smallFile, bigFile
		if oldWay {
			smallFile, bigFile = 0, 1<<62
		}
		defer func() { smallFile, bigFile = small, big }()
		h := newHarness(t)
		srv := testsrv.StartSSHD(t, true)
		srv.SetLatency(30 * time.Millisecond)
		site := h.addSFTP(t, srv, 4)
		remote, back := t.TempDir(), t.TempDir()
		if !upload {
			// Seed the server without latency counting towards the result.
			if err := os.CopyFS(filepath.Join(remote, filepath.Base(src)), os.DirFS(src)); err != nil {
				t.Fatal(err)
			}
		}
		started := time.Now()
		var job map[string]any
		if upload {
			job = h.run(t, Request{SourceSite: "local", TargetSite: site, Paths: []string{src}, TargetPath: remote})
		} else {
			job = h.run(t, Request{SourceSite: site, TargetSite: "local", Paths: []string{filepath.Join(remote, filepath.Base(src))}, TargetPath: back})
		}
		expectDone(t, job)
		t.Logf("%-34s %8.2fs", name, time.Since(started).Seconds())
	}
	measure("2000 small files up   - before", true, smallTree, true)
	measure("2000 small files up   - after", false, smallTree, true)
	measure("2000 small files down - before", true, smallTree, false)
	measure("2000 small files down - after", false, smallTree, false)
	measure("256 MB file down      - before", true, bigTree, false)
	measure("256 MB file down      - after", false, bigTree, false)
	measure("256 MB file up        - before", true, bigTree, true)
	measure("256 MB file up        - after", false, bigTree, true)
}
