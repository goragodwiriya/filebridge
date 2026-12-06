package fsx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"github.com/goragodwiriya/filebridge/internal/i18n"
)

// HostKeyVerifier pins SSH host keys on first use (config.HostKeys).
type HostKeyVerifier interface {
	// Verify returns "new", "match" or "changed" plus the pinned fingerprint.
	Verify(host string, port int, fingerprint string) (string, string)
}

// SFTPConfig is everything needed to open an SFTP connection.
type SFTPConfig struct {
	Host          string
	Port          int
	User          string
	Password      string
	PrivateKey    string
	Passphrase    string
	Timeout       time.Duration
	Keepalive     time.Duration
	StartPath     string
	HostKeys      HostKeyVerifier
	VerifyHostKey bool
}

// sshConn is the SSH connection every lane of one site shares. Lanes are
// SFTP channels multiplexed over it, so a parallel transfer costs no extra
// handshake and never runs into the server's MaxStartups limit.
type sshConn struct {
	client *ssh.Client
	refs   atomic.Int32
	stop   chan struct{}
	once   sync.Once
	exec   atomic.Int32 // 0 unknown, 1 works, -1 refused
	tar    atomic.Int32 // 0 unknown, 1 GNU tar or bsdtar, -1 none
}

func (c *sshConn) release() {
	if c.refs.Add(-1) <= 0 {
		c.once.Do(func() {
			close(c.stop)
			_ = c.client.Close()
		})
	}
}

// SFTP is one SFTP channel. The pooled driver browses; Fork() gives each
// transfer worker its own channel with its own flow-control window.
type SFTP struct {
	cfg    SFTPConfig
	conn   *sshConn
	client *sftp.Client
	home   string
	closed atomic.Bool
}

// DialSFTP connects, verifies the host key and opens the first channel.
func DialSFTP(cfg SFTPConfig) (*SFTP, error) {
	if cfg.Port == 0 {
		cfg.Port = 22
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 20 * time.Second
	}
	address := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))

	auth, err := sshAuth(cfg)
	if err != nil {
		return nil, err
	}

	var hostKeyErr error
	clientConfig := &ssh.ClientConfig{
		User:    cfg.User,
		Auth:    auth,
		Timeout: cfg.Timeout,
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			if !cfg.VerifyHostKey || cfg.HostKeys == nil {
				return nil
			}
			fingerprint := ssh.FingerprintSHA256(key)
			status, expected := cfg.HostKeys.Verify(cfg.Host, cfg.Port, fingerprint)
			if status == "changed" {
				hostKeyErr = ConnFail(i18n.T("fs.hostkey_changed", map[string]any{
					"host": cfg.Host, "port": cfg.Port, "expected": expected, "got": fingerprint,
				}), nil)
				return hostKeyErr
			}
			return nil
		},
	}

	raw, err := net.DialTimeout("tcp", address, cfg.Timeout)
	if err != nil {
		return nil, ConnFail(i18n.T("fs.unreachable", map[string]any{
			"host": cfg.Host, "port": cfg.Port, "error": err.Error(),
		}), nil)
	}
	_ = raw.SetDeadline(time.Now().Add(cfg.Timeout))
	conn, chans, reqs, err := ssh.NewClientConn(raw, address, clientConfig)
	if err != nil {
		_ = raw.Close()
		if hostKeyErr != nil {
			return nil, hostKeyErr
		}
		if strings.Contains(err.Error(), "unable to authenticate") {
			return nil, ConnFail(i18n.T("fs.ssh_auth", map[string]any{"user": cfg.User}), nil)
		}
		return nil, ConnFail(i18n.T("fs.ssh_handshake", map[string]any{"host": cfg.Host, "port": cfg.Port}), err)
	}
	_ = raw.SetDeadline(time.Time{})

	shared := &sshConn{client: ssh.NewClient(conn, chans, reqs), stop: make(chan struct{})}
	shared.refs.Store(1)
	go shared.keepalive(cfg.Keepalive)

	driver, err := openChannel(cfg, shared)
	if err != nil {
		shared.release()
		return nil, err
	}
	if cfg.StartPath != "" {
		driver.home = Normalise(cfg.StartPath)
	} else if wd, err := driver.client.Getwd(); err == nil {
		driver.home = Normalise(wd)
	} else {
		driver.home = "/"
	}
	return driver, nil
}

func openChannel(cfg SFTPConfig, shared *sshConn) (*SFTP, error) {
	client, err := sftp.NewClient(shared.client,
		sftp.MaxConcurrentRequestsPerFile(64),
		sftp.UseConcurrentReads(true),
		sftp.UseConcurrentWrites(true),
		sftp.UseFstat(true),
	)
	if err != nil {
		return nil, ConnFail(i18n.T("fs.ssh_subsystem"), err)
	}
	return &SFTP{cfg: cfg, conn: shared, client: client}, nil
}

func (c *sshConn) keepalive(every time.Duration) {
	if every <= 0 {
		every = 30 * time.Second
	}
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-c.stop:
			return
		case <-ticker.C:
			if _, _, err := c.client.SendRequest("keepalive@openssh.com", true, nil); err != nil {
				_ = c.client.Close()
				return
			}
		}
	}
}

func sshAuth(cfg SFTPConfig) ([]ssh.AuthMethod, error) {
	key := strings.TrimSpace(cfg.PrivateKey)
	if key != "" {
		if strings.HasPrefix(key, "ssh-") || strings.HasPrefix(key, "ecdsa-") ||
			strings.Contains(key, "BEGIN PUBLIC KEY") || strings.Contains(key, "BEGIN SSH2 PUBLIC KEY") {
			return nil, ConnFail(i18n.T("fs.key_public"), nil)
		}
		var signer ssh.Signer
		var err error
		if cfg.Passphrase != "" {
			signer, err = ssh.ParsePrivateKeyWithPassphrase([]byte(key), []byte(cfg.Passphrase))
		} else {
			signer, err = ssh.ParsePrivateKey([]byte(key))
		}
		if err != nil {
			return nil, ConnFail(i18n.T("fs.key_load", map[string]any{"error": err.Error()}), nil)
		}
		return []ssh.AuthMethod{ssh.PublicKeys(signer)}, nil
	}

	var methods []ssh.AuthMethod
	if cfg.Password != "" {
		password := cfg.Password
		methods = append(methods,
			ssh.Password(password),
			ssh.KeyboardInteractive(func(_, _ string, questions []string, _ []bool) ([]string, error) {
				answers := make([]string, len(questions))
				for i := range answers {
					answers[i] = password
				}
				return answers, nil
			}),
		)
		return methods, nil
	}
	// No secret stored: let the desktop's ssh-agent answer, which is what an
	// operator who already uses `ssh host` expects.
	if socket := os.Getenv("SSH_AUTH_SOCK"); socket != "" {
		if conn, err := net.Dial("unix", socket); err == nil {
			methods = append(methods, ssh.PublicKeysCallback(agent.NewClient(conn).Signers))
		}
	}
	methods = append(methods, ssh.KeyboardInteractive(func(_, _ string, q []string, _ []bool) ([]string, error) {
		return make([]string, len(q)), nil
	}))
	return methods, nil
}

// Fork opens another SFTP channel on the same SSH connection.
func (s *SFTP) Fork() (Driver, error) {
	if s.closed.Load() {
		return nil, ConnFail(i18n.T("fs.sftp_closed"), nil)
	}
	s.conn.refs.Add(1)
	lane, err := openChannel(s.cfg, s.conn)
	if err != nil {
		s.conn.release()
		return nil, err
	}
	lane.home = s.home
	return lane, nil
}

func (s *SFTP) Ping() error {
	if s.closed.Load() {
		return ConnFail(i18n.T("fs.sftp_closed"), nil)
	}
	done := make(chan error, 1)
	go func() {
		_, err := s.client.Getwd()
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			return ConnFail(i18n.T("fs.sftp_closed"), err)
		}
		return nil
	case <-time.After(s.cfg.Timeout):
		return ConnFail(i18n.T("fs.no_response", map[string]any{"timeout": int(s.cfg.Timeout.Seconds())}), nil)
	}
}

func (s *SFTP) Close() error {
	if s.closed.CompareAndSwap(false, true) {
		_ = s.client.Close()
		s.conn.release()
	}
	return nil
}

func (s *SFTP) Home() string { return s.home }

func (s *SFTP) wrap(msg string, err error) error {
	if err == nil {
		return nil
	}
	if IsConnError(err) || errors.Is(err, sftp.ErrSSHFxConnectionLost) {
		return ConnFail(msg, err)
	}
	return Fail(msg, err)
}

func (s *SFTP) List(ctx context.Context, p string) ([]Entry, error) {
	p = Normalise(p)
	infos, err := s.client.ReadDirContext(ctx, p)
	if err != nil {
		return nil, s.wrap(i18n.T("fs.list", map[string]any{"path": p}), err)
	}
	entries := make([]Entry, 0, len(infos))
	var links []int
	for _, info := range infos {
		name := info.Name()
		if name == "." || name == ".." {
			continue
		}
		e := sftpEntry(name, Join(p, name), info)
		if e.Type == "link" {
			links = append(links, len(entries))
		}
		entries = append(entries, e)
	}
	// Symlinks need a stat and a readlink each. The channel pipelines
	// requests, so resolving them side by side costs one round trip, not 2×n.
	if len(links) > 0 {
		var wg sync.WaitGroup
		sem := make(chan struct{}, 16)
		for _, index := range links {
			wg.Add(1)
			sem <- struct{}{}
			go func(e *Entry) {
				defer func() { <-sem; wg.Done() }()
				if target, err := s.client.ReadLink(e.Path); err == nil {
					e.Target = target
				}
				if resolved, err := s.client.Stat(e.Path); err == nil {
					e.TargetIsDir = resolved.IsDir()
					if !resolved.IsDir() {
						e.Size = resolved.Size()
					}
				}
			}(&entries[index])
		}
		wg.Wait()
	}
	return entries, nil
}

func sftpEntry(name, full string, info os.FileInfo) Entry {
	e := Entry{Name: name, Path: full, Type: "file", Size: info.Size(), Mtime: unix(info.ModTime())}
	mode := info.Mode()
	switch {
	case mode&os.ModeSymlink != 0:
		e.Type = "link"
	case mode.IsDir():
		e.Type = "dir"
		e.Size = 0
	}
	e.Perms = permsPtr(uint32(mode.Perm()))
	if st, ok := info.Sys().(*sftp.FileStat); ok {
		// The protocol carries numeric ids only.
		e.Owner = strconv.FormatUint(uint64(st.UID), 10)
		e.Group = strconv.FormatUint(uint64(st.GID), 10)
	}
	return e
}

func (s *SFTP) Stat(p string) (*Entry, error) {
	p = Normalise(p)
	info, err := s.client.Stat(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			// A dangling symlink still exists as a link.
			if linfo, lerr := s.client.Lstat(p); lerr == nil {
				e := sftpEntry(Name(p), p, linfo)
				return &e, nil
			}
			return nil, nil
		}
		return nil, s.wrap(i18n.T("fs.read", map[string]any{"path": p}), err)
	}
	e := sftpEntry(Name(p), p, info)
	return &e, nil
}

func (s *SFTP) Mkdir(p string) error {
	p = Normalise(p)
	if info, err := s.client.Stat(p); err == nil && info.IsDir() {
		return nil
	}
	if err := s.client.MkdirAll(p); err != nil {
		if info, statErr := s.client.Stat(p); statErr == nil && info.IsDir() {
			return nil
		}
		return s.wrap(i18n.T("fs.mkdir", map[string]any{"path": p}), err)
	}
	return nil
}

func (s *SFTP) Delete(p string, recursive bool) error {
	p = Normalise(p)
	if !recursive {
		if err := s.client.Remove(p); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return s.wrap(i18n.T("fs.delete", map[string]any{"path": p}), err)
		}
		return nil
	}
	// One `rm -rf` on the server beats a remove request per file by orders
	// of magnitude on a deep tree. Only when exec works, and verified after.
	if p != "/" && s.conn.exec.Load() >= 0 {
		if _, err := s.Exec(context.Background(), "rm -rf -- "+ShellQuote(p)+" && echo FB_OK"); err == nil {
			if _, statErr := s.client.Lstat(p); errors.Is(statErr, os.ErrNotExist) {
				return nil
			}
		}
	}
	if err := s.client.RemoveAll(p); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return s.wrap(i18n.T("fs.rmdir", map[string]any{"path": p}), err)
	}
	return nil
}

func (s *SFTP) Rename(from, to string) error {
	if err := s.client.Rename(Normalise(from), Normalise(to)); err != nil {
		return s.wrap(i18n.T("fs.rename", map[string]any{"path": from}), err)
	}
	return nil
}

func (s *SFTP) Chmod(p string, mode uint32) error {
	if err := s.client.Chmod(Normalise(p), os.FileMode(mode&0o7777)); err != nil {
		return s.wrap(i18n.T("fs.chmod", map[string]any{"path": p}), err)
	}
	return nil
}

func (s *SFTP) OpenRead(p string) (io.ReadCloser, error) {
	f, err := s.client.Open(Normalise(p))
	if err != nil {
		return nil, s.wrap(i18n.T("fs.read", map[string]any{"path": p}), err)
	}
	return f, nil
}

func (s *SFTP) OpenWrite(p string) (io.WriteCloser, error) {
	f, err := s.client.OpenFile(Normalise(p), os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
	if err != nil {
		return nil, s.wrap(i18n.T("fs.write", map[string]any{"path": p}), err)
	}
	return f, nil
}

func (s *SFTP) Realpath(p string) (string, error) {
	if p == "" {
		return s.home, nil
	}
	real, err := s.client.RealPath(Normalise(p))
	if err != nil {
		return "", s.wrap(i18n.T("fs.list", map[string]any{"path": p}), err)
	}
	return Normalise(real), nil
}

// Exec runs command in a new session channel. Accounts limited to SFTP
// refuse it; that answer is remembered for the life of the connection.
func (s *SFTP) Exec(ctx context.Context, command string) (string, error) {
	if s.conn.exec.Load() < 0 {
		return "", errors.New("exec refused")
	}
	session, err := s.conn.client.NewSession()
	if err != nil {
		s.conn.exec.Store(-1)
		return "", err
	}
	defer session.Close()
	type result struct {
		out []byte
		err error
	}
	done := make(chan result, 1)
	go func() {
		out, err := session.CombinedOutput(command)
		done <- result{out, err}
	}()
	select {
	case <-ctx.Done():
		_ = session.Signal(ssh.SIGTERM)
		_ = session.Close()
		return "", ctx.Err()
	case r := <-done:
		text := string(r.out)
		if r.err != nil {
			var exitErr *ssh.ExitError
			if !errors.As(r.err, &exitErr) {
				s.conn.exec.Store(-1)
			}
			return text, fmt.Errorf("%s: %w", strings.TrimSpace(text), r.err)
		}
		if !strings.Contains(text, "FB_OK") {
			return text, errors.New("no confirmation from remote shell")
		}
		s.conn.exec.Store(1)
		return text, nil
	}
}

func (s *SFTP) Capabilities() Caps {
	return Caps{Chmod: true, Resume: true, Exec: s.conn.exec.Load() >= 0, Owner: true, Symlink: true}
}

func (s *SFTP) Describe() string {
	return "SFTP - " + string(s.conn.client.ServerVersion()) + " (Go)"
}

// ShellQuote wraps value in single quotes for a POSIX shell.
func ShellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}
