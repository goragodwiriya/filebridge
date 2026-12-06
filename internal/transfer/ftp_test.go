package transfer

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/goragodwiriya/filebridge/internal/config"
	"github.com/goragodwiriya/filebridge/internal/fsx"
)

// FTP needs a real server. Point these at a Python with pyftpdlib and the
// server script from desktop/scripts/ftpd.py to run the test:
//
//	FB_FTPD_PY=/path/to/python FB_FTPD_SCRIPT=scripts/ftpd.py [FB_FTPD_CERT=cert.pem] go test ./internal/transfer -run FTP
func startFTPD(t *testing.T, root string, tls bool) int {
	t.Helper()
	python, script := os.Getenv("FB_FTPD_PY"), os.Getenv("FB_FTPD_SCRIPT")
	if python == "" || script == "" {
		t.Skip("FB_FTPD_PY / FB_FTPD_SCRIPT not set")
	}
	listener, _ := net.Listen("tcp", "127.0.0.1:0")
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	args := []string{script, root, strconv.Itoa(port), "plain"}
	if tls {
		cert := os.Getenv("FB_FTPD_CERT")
		if cert == "" {
			t.Skip("FB_FTPD_CERT not set")
		}
		args = []string{script, root, strconv.Itoa(port), "tls", cert}
	}
	cmd := exec.Command(python, args...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	for i := 0; i < 100; i++ {
		if c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port)); err == nil {
			c.Close()
			return port
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("ftpd did not start")
	return 0
}

func ftpRoundTrip(t *testing.T, protocol string, passive bool) {
	h := newHarness(t)
	root := t.TempDir()
	port := startFTPD(t, root, protocol == "ftps")
	site, err := h.sites.Save(config.Site{
		Name: "ftp", Protocol: protocol, Host: "127.0.0.1", Port: port,
		Username: "tester", Password: "secret", Passive: passive, Timeout: 10, Workers: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	local, back := t.TempDir(), t.TempDir()
	makeTree(t, filepath.Join(local, "tree"))

	job := h.run(t, Request{SourceSite: "local", TargetSite: site.ID, Paths: []string{filepath.Join(local, "tree")}, TargetPath: "/up"})
	expectDone(t, job)
	sameTree(t, filepath.Join(local, "tree"), filepath.Join(root, "up", "tree"))

	job = h.run(t, Request{SourceSite: site.ID, TargetSite: "local", Paths: []string{"/up/tree"}, TargetPath: back})
	expectDone(t, job)
	sameTree(t, filepath.Join(local, "tree"), filepath.Join(back, "tree"))

	// Same FTP site on both ends: reading and writing need separate connections.
	job = h.run(t, Request{SourceSite: site.ID, TargetSite: site.ID, Paths: []string{"/up/tree"}, TargetPath: "/again", Conflict: "rename"})
	expectDone(t, job)
	sameTree(t, filepath.Join(local, "tree"), filepath.Join(root, "again", "tree"))

	err = h.pool.Do(site.ID, func(d fsx.Driver, _ config.Site) error {
		entries, err := d.List(context.Background(), "/up/tree")
		if err != nil {
			return err
		}
		if len(entries) != 6 {
			t.Errorf("listing has %d entries", len(entries))
		}
		if err := d.Chmod("/up/tree/a.txt", 0o600); err != nil {
			t.Logf("chmod (server may not support SITE CHMOD): %v", err)
		}
		if err := d.Rename("/up/tree/a.txt", "/up/tree/renamed.txt"); err != nil {
			return err
		}
		entry, err := d.Stat("/up/tree/renamed.txt")
		if err != nil || entry == nil || entry.Size != 6 {
			t.Errorf("stat after rename: %+v %v", entry, err)
		}
		return d.Delete("/again", true)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "again")); !os.IsNotExist(err) {
		t.Fatal("recursive delete left the folder")
	}
}

func TestFTPPassive(t *testing.T) { ftpRoundTrip(t, "ftp", true) }
func TestFTPS(t *testing.T)       { ftpRoundTrip(t, "ftps", true) }

// Active mode on one connection. pyftpdlib's own active mode stalls with
// several sessions at once ("421 Active data channel timed out" - Python's
// ftplib hits it too), so the concurrent round trip above stays passive.
func TestFTPActive(t *testing.T) {
	root := t.TempDir()
	port := startFTPD(t, root, false)
	newHarness(t) // loads the strings
	d, err := fsx.DialFTP(fsx.FTPConfig{Host: "127.0.0.1", Port: port, User: "tester", Password: "secret", Passive: false, Timeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	payload := bytes.Repeat([]byte("active mode "), 50000)
	if err := d.Mkdir("/a/b"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		w, err := d.OpenWrite(fmt.Sprintf("/a/b/f%d.bin", i))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(payload); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		r, err := d.OpenRead(fmt.Sprintf("/a/b/f%d.bin", i))
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.Close(); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, payload) {
			t.Fatalf("round trip %d: %d bytes back of %d", i, len(got), len(payload))
		}
		entries, err := d.List(context.Background(), "/a/b")
		if err != nil || len(entries) != i+1 {
			t.Fatalf("list: %d entries, %v", len(entries), err)
		}
	}
}
