// Package fsx holds the protocol drivers. The UI and the transfer engine only
// ever talk to Driver - they never learn which protocol is behind it.
package fsx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// Entry is one row of a directory listing.
type Entry struct {
	Name        string
	Path        string
	Type        string // file | dir | link
	Size        int64
	Mtime       int64
	Perms       *uint32
	Owner       string
	Group       string
	Target      string
	TargetIsDir bool
}

// IsDir follows a symlink that points at a directory.
func (e *Entry) IsDir() bool {
	return e.Type == "dir" || (e.Type == "link" && e.TargetIsDir)
}

// Client is the JSON shape the page has always received (Entry::toArray()).
func (e *Entry) Client() map[string]any {
	isDir := e.IsDir()
	ext := ""
	if e.Type != "dir" {
		ext = Ext(e.Name)
	}
	icon, kind := "folder", "folder"
	if !isDir {
		icon, kind = Icon(ext), Colour(ext)
	}
	var perms, permsOct any
	if e.Perms != nil {
		perms = *e.Perms
		permsOct = fmt.Sprintf("%04o", *e.Perms)
	}
	var target any
	if e.Target != "" {
		target = e.Target
	}
	return map[string]any{
		"name":     e.Name,
		"path":     e.Path,
		"type":     e.Type,
		"isDir":    isDir,
		"size":     e.Size,
		"mtime":    e.Mtime,
		"perms":    perms,
		"permsOct": permsOct,
		"owner":    e.Owner,
		"group":    e.Group,
		"target":   target,
		"ext":      ext,
		"icon":     icon,
		"kind":     kind,
		"editable": !isDir && Editable(ext),
		"image":    !isDir && Image(ext),
		"hidden":   strings.HasPrefix(e.Name, "."),
	}
}

// Caps mirrors DriverInterface::capabilities().
type Caps struct {
	Chmod   bool `json:"chmod"`
	Resume  bool `json:"resume"`
	Exec    bool `json:"exec"`
	Owner   bool `json:"owner"`
	Symlink bool `json:"symlink"`
}

// Driver is one live connection.
type Driver interface {
	List(ctx context.Context, path string) ([]Entry, error)
	// Stat returns (nil, nil) when nothing exists at path.
	Stat(path string) (*Entry, error)
	// Mkdir creates path and any missing parents; an existing directory is fine.
	Mkdir(path string) error
	Delete(path string, recursive bool) error
	Rename(from, to string) error
	Chmod(path string, mode uint32) error
	OpenRead(path string) (io.ReadCloser, error)
	// OpenWrite creates or truncates path.
	OpenWrite(path string) (io.WriteCloser, error)
	Realpath(path string) (string, error)
	Home() string
	Capabilities() Caps
	Describe() string
	Close() error
}

// Execer runs a shell command on the remote host (same-host copies).
type Execer interface {
	Exec(ctx context.Context, command string) (string, error)
}

// Forker opens an independent lane for bulk work: a new SFTP channel on the
// same SSH connection, or a new FTP control connection. Transfers use one
// lane per worker so a big copy never queues behind - or in front of - the
// panel that is browsing the same server.
type Forker interface {
	Fork() (Driver, error)
}

// Pinger checks a pooled connection is still alive.
type Pinger interface {
	Ping() error
}

// ErrNotExist is returned for a path that is not there.
var ErrNotExist = errors.New("not found")

// Error is a driver failure with a user-facing message.
type Error struct {
	Msg  string
	Err  error
	Conn bool // the connection itself failed - worth reconnecting
}

func (e *Error) Error() string {
	if e.Err != nil && !strings.Contains(e.Msg, e.Err.Error()) {
		return e.Msg + " (" + e.Err.Error() + ")"
	}
	return e.Msg
}

func (e *Error) Unwrap() error { return e.Err }

// Fail wraps err with a translated message.
func Fail(msg string, err error) error { return &Error{Msg: msg, Err: err} }

// ConnFail marks a failure as a lost or refused connection.
func ConnFail(msg string, err error) error { return &Error{Msg: msg, Err: err, Conn: true} }

// IsConnError reports whether err means the connection should be rebuilt.
func IsConnError(err error) bool {
	if err == nil {
		return false
	}
	var fe *Error
	if errors.As(err, &fe) && fe.Conn {
		return true
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	text := err.Error()
	for _, needle := range []string{
		"connection lost", "use of closed network connection", "broken pipe",
		"connection reset", "EOF", "not open", "i/o timeout", "client closed",
	} {
		if strings.Contains(text, needle) {
			return true
		}
	}
	return false
}

func unix(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

func permsPtr(mode uint32) *uint32 {
	m := mode & 0o777
	return &m
}
