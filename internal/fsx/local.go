package fsx

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/goragodwiriya/filebridge/internal/i18n"
)

// Local is this computer's own filesystem - all of it. The user's own account
// is the fence: the driver goes wherever the operating system lets it go.
//
// Paths stay POSIX inside the app. On Windows "/" lists the drives and
// "/C:/Users" maps to C:\Users (see osPath / appPath).
type Local struct {
	start string
}

// NewLocal returns the local driver. start is the folder a fresh panel opens
// in; empty means the user's home directory.
func NewLocal(start string) *Local { return &Local{start: start} }

func (l *Local) Home() string {
	if l.start != "" {
		return Normalise(l.start)
	}
	if home, err := os.UserHomeDir(); err == nil {
		return appPath(home)
	}
	return "/"
}

func (l *Local) List(ctx context.Context, p string) ([]Entry, error) {
	p = Normalise(p)
	if runtime.GOOS == "windows" && p == "/" {
		return windowsDrives(), nil
	}
	dir := osPath(p)
	items, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			return nil, Fail(i18n.T("fs.denied", map[string]any{"path": p}), nil)
		}
		if info, statErr := os.Stat(dir); statErr == nil && !info.IsDir() {
			return nil, Fail(i18n.T("fs.not_dir", map[string]any{"path": p}), nil)
		}
		return nil, Fail(i18n.T("fs.list", map[string]any{"path": p}), err)
	}
	entries := make([]Entry, 0, len(items))
	for _, item := range items {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		full := Join(p, item.Name())
		info, err := item.Info()
		if err != nil {
			// Vanished between readdir and lstat - not worth failing the folder.
			continue
		}
		entries = append(entries, l.toEntry(item.Name(), full, info))
	}
	return entries, nil
}

func (l *Local) toEntry(name, full string, info fs.FileInfo) Entry {
	e := Entry{Name: name, Path: full, Type: "file", Mtime: unix(info.ModTime())}
	mode := info.Mode()
	switch {
	case mode&fs.ModeSymlink != 0:
		e.Type = "link"
		if target, err := os.Readlink(osPath(full)); err == nil {
			e.Target = target
		}
		if resolved, err := os.Stat(osPath(full)); err == nil {
			e.TargetIsDir = resolved.IsDir()
			if !resolved.IsDir() {
				e.Size = resolved.Size()
			}
		}
	case mode.IsDir():
		e.Type = "dir"
	default:
		e.Size = info.Size()
	}
	e.Perms = permsPtr(uint32(mode.Perm()))
	e.Owner, e.Group = ownerOf(info)
	return e
}

func (l *Local) Stat(p string) (*Entry, error) {
	p = Normalise(p)
	if runtime.GOOS == "windows" && p == "/" {
		return &Entry{Name: "/", Path: "/", Type: "dir"}, nil
	}
	info, err := os.Lstat(osPath(p))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, Fail(i18n.T("fs.read", map[string]any{"path": p}), err)
	}
	e := l.toEntry(Name(p), p, info)
	return &e, nil
}

func (l *Local) Mkdir(p string) error {
	p = Normalise(p)
	if err := os.MkdirAll(osPath(p), 0o755); err != nil {
		return Fail(i18n.T("fs.mkdir", map[string]any{"path": p}), err)
	}
	return nil
}

func (l *Local) Delete(p string, recursive bool) error {
	p = Normalise(p)
	target := osPath(p)
	info, err := os.Lstat(target)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return Fail(i18n.T("fs.delete", map[string]any{"path": p}), err)
	}
	if info.IsDir() && recursive {
		if err := os.RemoveAll(target); err != nil {
			return Fail(i18n.T("fs.rmdir", map[string]any{"path": p}), err)
		}
		return nil
	}
	if err := os.Remove(target); err != nil {
		if info.IsDir() {
			return Fail(i18n.T("fs.not_empty", map[string]any{"path": p}), err)
		}
		return Fail(i18n.T("fs.delete", map[string]any{"path": p}), err)
	}
	return nil
}

func (l *Local) Rename(from, to string) error {
	if err := os.Rename(osPath(Normalise(from)), osPath(Normalise(to))); err != nil {
		return Fail(i18n.T("fs.rename", map[string]any{"path": from}), err)
	}
	return nil
}

func (l *Local) Chmod(p string, mode uint32) error {
	if err := os.Chmod(osPath(Normalise(p)), fs.FileMode(mode&0o7777)); err != nil {
		return Fail(i18n.T("fs.chmod", map[string]any{"path": p}), err)
	}
	return nil
}

func (l *Local) OpenRead(p string) (io.ReadCloser, error) {
	f, err := os.Open(osPath(Normalise(p)))
	if err != nil {
		return nil, Fail(i18n.T("fs.read", map[string]any{"path": p}), err)
	}
	return f, nil
}

func (l *Local) OpenWrite(p string) (io.WriteCloser, error) {
	f, err := os.OpenFile(osPath(Normalise(p)), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, Fail(i18n.T("fs.write", map[string]any{"path": p}), err)
	}
	return f, nil
}

func (l *Local) Realpath(p string) (string, error) {
	if p == "" {
		return l.Home(), nil
	}
	p = Normalise(p)
	if runtime.GOOS == "windows" && p == "/" {
		return "/", nil
	}
	real, err := filepath.EvalSymlinks(osPath(p))
	if err != nil {
		if _, statErr := os.Stat(osPath(p)); statErr != nil {
			return "", Fail(i18n.T("fs.list", map[string]any{"path": p}), statErr)
		}
		return p, nil
	}
	return appPath(real), nil
}

func (l *Local) Capabilities() Caps {
	return Caps{Chmod: runtime.GOOS != "windows", Resume: true, Owner: runtime.GOOS != "windows", Symlink: true}
}

func (l *Local) Describe() string { return i18n.T("fs.local") }

func (l *Local) Close() error { return nil }

// Fork returns the same driver: the filesystem needs no extra connection.
func (l *Local) Fork() (Driver, error) { return l, nil }

// ── path mapping ────────────────────────────────────────────────────────────

// osPath turns an app path into the host's own form.
func osPath(p string) string {
	if runtime.GOOS != "windows" {
		return p
	}
	trimmed := strings.TrimPrefix(p, "/")
	if len(trimmed) >= 2 && trimmed[1] == ':' {
		rest := trimmed[2:]
		if rest == "" {
			rest = "/"
		}
		return strings.ToUpper(trimmed[:1]) + ":" + filepath.FromSlash(rest)
	}
	return filepath.FromSlash(p)
}

// appPath turns a host path into the app's POSIX form.
func appPath(p string) string {
	if runtime.GOOS != "windows" {
		return Normalise(p)
	}
	p = filepath.ToSlash(p)
	if len(p) >= 2 && p[1] == ':' {
		return Normalise("/" + strings.ToUpper(p[:1]) + ":" + p[2:])
	}
	return Normalise(p)
}

// AppPath is appPath for callers outside the package (dropped files, dialogs).
func AppPath(p string) string { return appPath(p) }

// OSPath is osPath for callers outside the package.
func OSPath(p string) string { return osPath(p) }

func windowsDrives() []Entry {
	var out []Entry
	for letter := 'A'; letter <= 'Z'; letter++ {
		root := string(letter) + ":\\"
		if _, err := os.Stat(root); err == nil {
			name := string(letter) + ":"
			out = append(out, Entry{Name: name, Path: "/" + name, Type: "dir"})
		}
	}
	return out
}

// ── owner names ─────────────────────────────────────────────────────────────

// Account lookups can be network calls (LDAP, AD); a folder of thousands of
// files holds a handful of ids, so the answers are kept for the session.
var (
	nameMu sync.Mutex
	users  = map[uint32]string{}
	groups = map[uint32]string{}
)
