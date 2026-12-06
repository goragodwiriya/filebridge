package fsx

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/crypto/ssh"

	"github.com/goragodwiriya/filebridge/internal/i18n"
)

func i18nT(key, p string) string { return i18n.T(key, map[string]any{"path": p}) }

// Archiver moves many files as one tar stream instead of one request chain
// per file. Over SSH a small file otherwise costs an open, a write and a
// close - three round trips - so a folder of thousands of them is bound by
// latency, not bandwidth. Through tar it is bound by bandwidth again.
//
// Member names are absolute paths without the leading slash (prefixed "./"),
// so a stream read from one site can be renamed and written to another.
type Archiver interface {
	// ArchiveReady reports whether this connection can stream tar at all.
	ArchiveReady(ctx context.Context) bool
	// TarRead streams the regular files at paths (symlinks followed, no
	// recursion). A path that cannot be read is left out of the stream.
	TarRead(ctx context.Context, paths []string) (io.ReadCloser, error)
	// TarWrite extracts the tar written to it relative to "/". Close waits
	// for the last file to land and reports any failure.
	TarWrite(ctx context.Context) (io.WriteCloser, error)
}

// RandomAccess drivers can read and write a file at offsets, so one big file
// can be moved as several ranges at once over separate channels.
type RandomAccess interface {
	OpenReaderAt(path string) (ReaderAtCloser, error)
	// OpenWriterAt opens an existing file for writing without truncating it.
	OpenWriterAt(path string) (WriterAtCloser, error)
}

type ReaderAtCloser interface {
	io.ReaderAt
	io.Closer
}

type WriterAtCloser interface {
	io.WriterAt
	io.Closer
}

// MemberName is the tar name used for an app path.
func MemberName(p string) string { return "./" + strings.TrimPrefix(Normalise(p), "/") }

// MemberPath turns a tar name back into an app path, or "" if it does not
// stay inside "/" once cleaned.
func MemberPath(name string) string {
	if name == "" || strings.Contains(name, "\x00") {
		return ""
	}
	for _, part := range strings.Split(strings.ReplaceAll(name, `\`, "/"), "/") {
		if part == ".." {
			return ""
		}
	}
	p := Normalise("/" + name)
	if p == "/" {
		return ""
	}
	return p
}

// ── local ───────────────────────────────────────────────────────────────────

func (l *Local) ArchiveReady(context.Context) bool { return true }

func (l *Local) TarRead(ctx context.Context, paths []string) (io.ReadCloser, error) {
	pr, pw := io.Pipe()
	go func() {
		tw := tar.NewWriter(pw)
		var err error
		for _, p := range paths {
			if ctx.Err() != nil {
				err = ctx.Err()
				break
			}
			if err = addLocalFile(tw, p); err != nil {
				break
			}
		}
		if err == nil {
			err = tw.Close()
		}
		pw.CloseWithError(err)
	}()
	return pr, nil
}

// addLocalFile writes one file; one that has gone or is not a regular file
// is skipped, and the caller's fallback reports it properly.
func addLocalFile(tw *tar.Writer, p string) error {
	f, err := os.Open(osPath(Normalise(p)))
	if err != nil {
		return nil
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	header := &tar.Header{
		Typeflag: tar.TypeReg,
		Name:     MemberName(p),
		Size:     info.Size(),
		Mode:     int64(info.Mode().Perm()),
		ModTime:  info.ModTime(),
		Format:   tar.FormatPAX,
	}
	if err := tw.WriteHeader(header); err != nil {
		return err
	}
	// A file that grows or shrinks while it is read would break the stream:
	// exactly the size announced is sent, padded if it shrank.
	n, err := io.CopyN(tw, f, info.Size())
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if n < info.Size() {
		_, err = io.CopyN(tw, zeroReader{}, info.Size()-n)
	}
	return err
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func (l *Local) TarWrite(ctx context.Context) (io.WriteCloser, error) {
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := extractLocal(ctx, pr)
		pr.CloseWithError(err)
		done <- err
	}()
	return &pipeWriter{PipeWriter: pw, done: done}, nil
}

func extractLocal(ctx context.Context, r io.Reader) error {
	tr := tar.NewReader(r)
	made := map[string]bool{}
	for {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if header.Typeflag != tar.TypeReg {
			continue
		}
		p := MemberPath(header.Name)
		if p == "" {
			return fmt.Errorf("unsafe name in archive: %q", header.Name)
		}
		target := osPath(p)
		if dir := filepath.Dir(target); !made[dir] {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return err
			}
			made[dir] = true
		}
		mode := os.FileMode(header.Mode).Perm()
		if mode == 0 {
			mode = 0o644
		}
		f, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
		if err != nil {
			return err
		}
		_, err = io.Copy(f, tr)
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			_ = os.Remove(target)
			return err
		}
		_ = os.Chtimes(target, header.ModTime, header.ModTime)
	}
}

type pipeWriter struct {
	*io.PipeWriter
	done chan error
}

func (w *pipeWriter) Close() error {
	_ = w.PipeWriter.Close()
	return <-w.done
}

func (l *Local) OpenReaderAt(p string) (ReaderAtCloser, error) {
	f, err := os.Open(osPath(Normalise(p)))
	if err != nil {
		return nil, Fail(i18nT("fs.read", p), err)
	}
	return f, nil
}

func (l *Local) OpenWriterAt(p string) (WriterAtCloser, error) {
	f, err := os.OpenFile(osPath(Normalise(p)), os.O_WRONLY, 0)
	if err != nil {
		return nil, Fail(i18nT("fs.write", p), err)
	}
	return f, nil
}

// ── SFTP ────────────────────────────────────────────────────────────────────

// ArchiveReady asks the server once per connection for a POSIX shell with
// GNU tar or bsdtar. Accounts limited to SFTP, Windows servers and anything
// else simply keep using SFTP file by file.
func (s *SFTP) ArchiveReady(ctx context.Context) bool {
	switch s.conn.tar.Load() {
	case 1:
		return true
	case -1:
		return false
	}
	out, err := s.Exec(ctx, "uname -s >/dev/null && tar --version 2>&1 | head -n 1 && echo FB_OK")
	ok := err == nil && (strings.Contains(out, "GNU tar") || strings.Contains(out, "bsdtar"))
	if ctx.Err() != nil {
		return false
	}
	if ok {
		s.conn.tar.Store(1)
	} else {
		s.conn.tar.Store(-1)
	}
	return ok
}

func (s *SFTP) TarRead(ctx context.Context, paths []string) (io.ReadCloser, error) {
	session, err := s.conn.client.NewSession()
	if err != nil {
		return nil, err
	}
	stdin, err := session.StdinPipe()
	if err != nil {
		session.Close()
		return nil, err
	}
	stdout, err := session.StdoutPipe()
	if err != nil {
		session.Close()
		return nil, err
	}
	stderr := &capped{max: 4096}
	session.Stderr = stderr
	if err := session.Start("tar -cf - -C / --null --no-recursion -h -T -"); err != nil {
		session.Close()
		return nil, err
	}
	go func() {
		var list bytes.Buffer
		for _, p := range paths {
			list.WriteString(MemberName(p))
			list.WriteByte(0)
		}
		_, _ = stdin.Write(list.Bytes())
		_ = stdin.Close()
	}()
	stop := context.AfterFunc(ctx, func() { _ = session.Close() })
	return &remoteReader{Reader: stdout, session: session, stop: stop}, nil
}

type remoteReader struct {
	io.Reader
	session *ssh.Session
	stop    func() bool
	once    sync.Once
}

// Close ends the remote tar. Its exit status is not interesting: a file
// that could not be read is simply missing from the stream, and the caller
// moves whatever is missing the slow way, which reports the real error.
func (r *remoteReader) Close() error {
	r.once.Do(func() {
		r.stop()
		_ = r.session.Close()
	})
	return nil
}

func (s *SFTP) TarWrite(ctx context.Context) (io.WriteCloser, error) {
	session, err := s.conn.client.NewSession()
	if err != nil {
		return nil, err
	}
	stdin, err := session.StdinPipe()
	if err != nil {
		session.Close()
		return nil, err
	}
	output := &capped{max: 4096}
	session.Stdout = output
	session.Stderr = output
	if err := session.Start("tar -xf - -C / --no-same-owner"); err != nil {
		session.Close()
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = session.Close() })
	return &remoteWriter{WriteCloser: stdin, session: session, output: output, stop: stop}, nil
}

type remoteWriter struct {
	io.WriteCloser
	session *ssh.Session
	output  *capped
	stop    func() bool
}

func (w *remoteWriter) Close() error {
	_ = w.WriteCloser.Close()
	err := w.session.Wait()
	w.stop()
	_ = w.session.Close()
	if err != nil {
		text := strings.TrimSpace(w.output.String())
		if text == "" {
			text = err.Error()
		}
		return errors.New(text)
	}
	return nil
}

// capped keeps the first max bytes written to it - enough for an error.
type capped struct {
	mu  sync.Mutex
	buf bytes.Buffer
	max int
}

func (c *capped) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if room := c.max - c.buf.Len(); room > 0 {
		c.buf.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

func (c *capped) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

func (s *SFTP) OpenReaderAt(p string) (ReaderAtCloser, error) {
	f, err := s.client.Open(Normalise(p))
	if err != nil {
		return nil, s.wrap(i18nT("fs.read", p), err)
	}
	return f, nil
}

func (s *SFTP) OpenWriterAt(p string) (WriterAtCloser, error) {
	f, err := s.client.OpenFile(Normalise(p), os.O_WRONLY)
	if err != nil {
		return nil, s.wrap(i18nT("fs.write", p), err)
	}
	return f, nil
}
