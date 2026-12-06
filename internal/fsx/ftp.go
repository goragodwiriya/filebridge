package fsx

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/goragodwiriya/filebridge/internal/i18n"
)

// FTPConfig is everything needed to open an FTP or explicit-FTPS connection.
type FTPConfig struct {
	Host      string
	Port      int
	User      string
	Password  string
	TLS       bool
	Passive   bool
	Timeout   time.Duration
	StartPath string
}

// FTP speaks the protocol directly rather than through a library, because
// the panel needs what the libraries drop: permissions and owners from MLSD
// or `LIST -la`, SITE CHMOD, and active mode for the servers that want it.
//
// One control connection carries one command at a time, so every method
// takes the lock; a download keeps it until its reader is closed. Transfers
// fork their own connections.
type FTP struct {
	cfg      FTPConfig
	mu       sync.Mutex
	raw      net.Conn
	text     *textproto.Conn
	tlsConf  *tls.Config
	protP    bool
	hasMLSD  bool
	features map[string]string
	home     string
	closed   bool
}

// DialFTP connects and logs in.
func DialFTP(cfg FTPConfig) (*FTP, error) {
	if cfg.Port == 0 {
		cfg.Port = 21
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 20 * time.Second
	}
	if cfg.User == "" {
		cfg.User = "anonymous"
	}
	f := &FTP{cfg: cfg, hasMLSD: true}
	if err := f.connect(); err != nil {
		return nil, err
	}
	return f, nil
}

func (f *FTP) scheme() string {
	if f.cfg.TLS {
		return "ftps"
	}
	return "ftp"
}

func (f *FTP) connect() error {
	address := net.JoinHostPort(f.cfg.Host, strconv.Itoa(f.cfg.Port))
	unreachable := func(err error) error {
		return ConnFail(i18n.T("fs.ftp_unreachable", map[string]any{
			"url": f.scheme() + "://" + f.cfg.Host, "port": f.cfg.Port,
		}), err)
	}
	conn, err := net.DialTimeout("tcp", address, f.cfg.Timeout)
	if err != nil {
		return unreachable(err)
	}
	f.raw = conn
	f.text = textproto.NewConn(conn)
	if _, _, err := f.read(220); err != nil {
		_ = conn.Close()
		return unreachable(err)
	}

	if f.cfg.TLS {
		f.tlsConf = &tls.Config{
			ServerName: f.cfg.Host,
			// FTPS servers in the wild mostly carry self-signed
			// certificates, so the certificate is not verified.
			InsecureSkipVerify: true,
			ClientSessionCache: tls.NewLRUClientSessionCache(16),
		}
		if _, _, err := f.cmd(234, "AUTH TLS"); err != nil {
			_ = conn.Close()
			return unreachable(err)
		}
		secure := tls.Client(conn, f.tlsConf)
		_ = secure.SetDeadline(time.Now().Add(f.cfg.Timeout))
		if err := secure.Handshake(); err != nil {
			_ = conn.Close()
			return unreachable(err)
		}
		_ = secure.SetDeadline(time.Time{})
		f.raw = secure
		f.text = textproto.NewConn(secure)
	}

	code, _, err := f.cmd(-1, "USER %s", f.cfg.User)
	if err == nil && code == 331 {
		code, _, err = f.cmd(-1, "PASS %s", f.cfg.Password)
	}
	if err != nil || (code != 230 && code != 202) {
		_ = f.raw.Close()
		return ConnFail(i18n.T("fs.ftp_login", map[string]any{"user": f.cfg.User}), err)
	}

	if f.cfg.TLS {
		_, _, _ = f.cmd(200, "PBSZ 0")
		if _, _, err := f.cmd(200, "PROT P"); err == nil {
			f.protP = true
		}
	}

	f.features = map[string]string{}
	if code, msg, err := f.cmd(-1, "FEAT"); err == nil && code == 211 {
		for _, line := range strings.Split(msg, "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "Features") || strings.HasPrefix(line, "End") {
				continue
			}
			name, args, _ := strings.Cut(line, " ")
			f.features[strings.ToUpper(name)] = args
		}
	}
	if _, ok := f.features["UTF8"]; ok {
		_, _, _ = f.cmd(-1, "OPTS UTF8 ON")
	}
	if _, ok := f.features["MLST"]; !ok {
		f.hasMLSD = false
	}
	_, _, _ = f.cmd(200, "TYPE I")

	if f.cfg.StartPath != "" {
		f.home = Normalise(f.cfg.StartPath)
	} else if pwd, err := f.pwd(); err == nil {
		f.home = pwd
	} else {
		f.home = "/"
	}
	return nil
}

// ── control channel ─────────────────────────────────────────────────────────

func (f *FTP) read(expect int) (int, string, error) {
	_ = f.raw.SetReadDeadline(time.Now().Add(f.cfg.Timeout))
	code, msg, err := f.text.ReadResponse(0)
	_ = f.raw.SetReadDeadline(time.Time{})
	if err != nil {
		var protoErr *textproto.Error
		if !errors.As(err, &protoErr) {
			return code, msg, ConnFail(i18n.T("fs.ftp_closed"), err)
		}
	}
	if expect > 0 && code != expect {
		return code, msg, fmt.Errorf("%d %s", code, msg)
	}
	if expect < 0 && code >= 400 {
		return code, msg, fmt.Errorf("%d %s", code, msg)
	}
	return code, msg, nil
}

// cmd sends one command and reads the reply. expect > 0 demands that exact
// code; -1 accepts anything below 400.
func (f *FTP) cmd(expect int, format string, args ...any) (int, string, error) {
	if f.closed {
		return 0, "", ConnFail(i18n.T("fs.ftp_closed"), nil)
	}
	_ = f.raw.SetWriteDeadline(time.Now().Add(f.cfg.Timeout))
	err := f.text.PrintfLine(format, args...)
	_ = f.raw.SetWriteDeadline(time.Time{})
	if err != nil {
		return 0, "", ConnFail(i18n.T("fs.ftp_closed"), err)
	}
	return f.read(expect)
}

func (f *FTP) pwd() (string, error) {
	_, msg, err := f.cmd(257, "PWD")
	if err != nil {
		return "", err
	}
	start := strings.Index(msg, `"`)
	end := strings.LastIndex(msg, `"`)
	if start < 0 || end <= start {
		return "", errors.New("unexpected PWD reply: " + msg)
	}
	return Normalise(strings.ReplaceAll(msg[start+1:end], `""`, `"`)), nil
}

// ── data channel ────────────────────────────────────────────────────────────

var pasvRe = regexp.MustCompile(`(\d+),(\d+),(\d+),(\d+),(\d+),(\d+)`)

// openData negotiates a data connection and issues command on it. For
// passive mode the socket is dialled first; for active mode the server
// connects back to a listener after the command is accepted.
func (f *FTP) openData(command string) (net.Conn, error) {
	var listener net.Listener
	var dataAddr string
	if f.cfg.Passive {
		host, _, _ := net.SplitHostPort(f.raw.RemoteAddr().String())
		if code, msg, err := f.cmd(-1, "EPSV"); err == nil && code == 229 {
			start, end := strings.Index(msg, "(|||"), strings.LastIndex(msg, "|)")
			if start >= 0 && end > start+4 {
				dataAddr = net.JoinHostPort(host, msg[start+4:end])
			}
		}
		if dataAddr == "" {
			_, msg, err := f.cmd(227, "PASV")
			if err != nil {
				return nil, err
			}
			m := pasvRe.FindStringSubmatch(msg)
			if m == nil {
				return nil, errors.New("bad PASV reply: " + msg)
			}
			hi, _ := strconv.Atoi(m[5])
			lo, _ := strconv.Atoi(m[6])
			// The advertised address is often a private one behind NAT; the
			// control connection's peer is the address that actually works.
			dataAddr = net.JoinHostPort(host, strconv.Itoa(hi*256+lo))
		}
	} else {
		local, _, _ := net.SplitHostPort(f.raw.LocalAddr().String())
		var err error
		listener, err = net.Listen("tcp", net.JoinHostPort(local, "0"))
		if err != nil {
			return nil, err
		}
		_, portText, _ := net.SplitHostPort(listener.Addr().String())
		port, _ := strconv.Atoi(portText)
		ip := net.ParseIP(local).To4()
		if ip == nil {
			_ = listener.Close()
			return nil, errors.New("active mode needs an IPv4 control connection")
		}
		if _, _, err := f.cmd(200, "PORT %d,%d,%d,%d,%d,%d", ip[0], ip[1], ip[2], ip[3], port/256, port%256); err != nil {
			_ = listener.Close()
			return nil, err
		}
	}

	var conn net.Conn
	var err error
	if listener == nil {
		conn, err = net.DialTimeout("tcp", dataAddr, f.cfg.Timeout)
		if err != nil {
			return nil, err
		}
	}

	code, msg, err := f.cmd(-1, "%s", command)
	if err == nil && code != 125 && code != 150 {
		err = fmt.Errorf("%d %s", code, msg)
	}
	if err != nil {
		if conn != nil {
			_ = conn.Close()
		}
		if listener != nil {
			_ = listener.Close()
		}
		return nil, err
	}

	if listener != nil {
		if tcp, ok := listener.(*net.TCPListener); ok {
			_ = tcp.SetDeadline(time.Now().Add(f.cfg.Timeout))
		}
		conn, err = listener.Accept()
		_ = listener.Close()
		if err != nil {
			return nil, err
		}
	}

	if f.protP {
		secure := tls.Client(conn, f.tlsConf)
		_ = secure.SetDeadline(time.Now().Add(f.cfg.Timeout))
		if err := secure.Handshake(); err != nil {
			_ = conn.Close()
			return nil, err
		}
		_ = secure.SetDeadline(time.Time{})
		conn = secure
	}
	return conn, nil
}

// finishData closes the data socket and collects the transfer's final reply.
//
// The socket is half-closed and drained before it is closed. Closing a TCP
// socket that still holds unread input sends a reset instead of a FIN, and a
// reset makes the server throw away whatever it had not yet written to disk -
// over FTPS there is always such input (TLS 1.3 session tickets, the server's
// close_notify), which is exactly how an upload ends up a few KB short.
func (f *FTP) finishData(conn net.Conn) error {
	switch c := conn.(type) {
	case *tls.Conn:
		_ = c.CloseWrite()
		if tcp, ok := c.NetConn().(*net.TCPConn); ok {
			_ = tcp.CloseWrite()
		}
	case *net.TCPConn:
		_ = c.CloseWrite()
	}
	_ = conn.SetReadDeadline(time.Now().Add(f.cfg.Timeout))
	_, _ = io.Copy(io.Discard, conn)
	_ = conn.Close()
	code, msg, err := f.read(-1)
	if err != nil {
		return err
	}
	if code != 226 && code != 250 {
		return fmt.Errorf("%d %s", code, msg)
	}
	return nil
}

func (f *FTP) readLines(command string) ([]string, error) {
	conn, err := f.openData(command)
	if err != nil {
		return nil, err
	}
	var lines []string
	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	_ = conn.SetReadDeadline(time.Now().Add(f.cfg.Timeout * 3))
	for scanner.Scan() {
		lines = append(lines, strings.TrimRight(scanner.Text(), "\r"))
	}
	scanErr := scanner.Err()
	if err := f.finishData(conn); err != nil {
		return nil, err
	}
	return lines, scanErr
}

// ── Driver ──────────────────────────────────────────────────────────────────

func (f *FTP) Home() string { return f.home }

// Fork opens another control connection.
func (f *FTP) Fork() (Driver, error) {
	lane, err := DialFTP(f.cfg)
	if err != nil {
		return nil, err
	}
	lane.home = f.home
	return lane, nil
}

func (f *FTP) Ping() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, _, err := f.cmd(200, "NOOP")
	if err != nil {
		return ConnFail(i18n.T("fs.ftp_closed"), err)
	}
	return nil
}

func (f *FTP) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return nil
	}
	_ = f.raw.SetDeadline(time.Now().Add(2 * time.Second))
	_ = f.text.PrintfLine("QUIT")
	f.closed = true
	return f.raw.Close()
}

func (f *FTP) wrap(msg string, err error) error {
	if err == nil {
		return nil
	}
	if IsConnError(err) {
		return ConnFail(msg, err)
	}
	return Fail(msg, err)
}

func (f *FTP) List(ctx context.Context, p string) ([]Entry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.list(Normalise(p))
}

func (f *FTP) list(p string) ([]Entry, error) {
	if f.hasMLSD {
		lines, err := f.readLines("MLSD " + p)
		if err == nil {
			return parseMLSD(lines, p), nil
		}
		if IsConnError(err) {
			return nil, f.wrap(i18n.T("fs.list", map[string]any{"path": p}), err)
		}
		if !strings.HasPrefix(err.Error(), "550") {
			f.hasMLSD = false // the server does not speak MLSD, fall back once
		} else {
			return nil, f.wrap(i18n.T("fs.list", map[string]any{"path": p}), err)
		}
	}
	lines, err := f.readLines("LIST -la " + ftpQuote(p))
	if err != nil && !IsConnError(err) {
		lines, err = f.readLines("LIST " + p)
	}
	if err != nil {
		return nil, f.wrap(i18n.T("fs.list", map[string]any{"path": p}), err)
	}
	return parseList(lines, p), nil
}

func (f *FTP) Stat(p string) (*Entry, error) {
	p = Normalise(p)
	if p == "/" {
		return &Entry{Name: "/", Path: "/", Type: "dir"}, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	entries, err := f.list(Parent(p))
	if err != nil {
		if IsConnError(err) {
			return nil, err
		}
		return nil, nil
	}
	name := Name(p)
	for i := range entries {
		if entries[i].Name == name {
			return &entries[i], nil
		}
	}
	return nil, nil
}

func (f *FTP) Mkdir(p string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	p = Normalise(p)
	// Parents one level at a time; servers rarely support recursive MKD.
	current := ""
	for _, segment := range strings.Split(strings.Trim(p, "/"), "/") {
		if segment == "" {
			continue
		}
		current += "/" + segment
		if _, _, err := f.cmd(250, "CWD %s", current); err == nil {
			continue
		}
		if _, _, err := f.cmd(257, "MKD %s", current); err != nil {
			if IsConnError(err) {
				return f.wrap(i18n.T("fs.mkdir", map[string]any{"path": current}), err)
			}
			// Another worker may have just made it.
			if _, _, cwdErr := f.cmd(250, "CWD %s", current); cwdErr != nil {
				return f.wrap(i18n.T("fs.mkdir", map[string]any{"path": current}), err)
			}
		}
	}
	_, _, _ = f.cmd(250, "CWD %s", f.home)
	return nil
}

func (f *FTP) Delete(p string, recursive bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.delete(Normalise(p), recursive)
}

func (f *FTP) delete(p string, recursive bool) error {
	if _, _, err := f.cmd(250, "DELE %s", p); err == nil {
		return nil
	} else if IsConnError(err) {
		return f.wrap(i18n.T("fs.delete", map[string]any{"path": p}), err)
	}
	if recursive {
		entries, err := f.list(p)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := f.delete(entry.Path, entry.Type == "dir"); err != nil {
				return err
			}
		}
	}
	if _, _, err := f.cmd(250, "RMD %s", p); err != nil {
		key := "fs.delete"
		if recursive {
			key = "fs.rmdir"
		}
		return f.wrap(i18n.T(key, map[string]any{"path": p}), err)
	}
	return nil
}

func (f *FTP) Rename(from, to string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, _, err := f.cmd(350, "RNFR %s", Normalise(from)); err != nil {
		return f.wrap(i18n.T("fs.rename", map[string]any{"path": from}), err)
	}
	if _, _, err := f.cmd(250, "RNTO %s", Normalise(to)); err != nil {
		return f.wrap(i18n.T("fs.rename", map[string]any{"path": from}), err)
	}
	return nil
}

func (f *FTP) Chmod(p string, mode uint32) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, _, err := f.cmd(200, "SITE CHMOD %o %s", mode&0o7777, Normalise(p)); err != nil {
		return f.wrap(i18n.T("fs.chmod_ftp"), err)
	}
	return nil
}

// ftpStream keeps the control connection locked while data flows.
type ftpStream struct {
	f    *FTP
	conn net.Conn
	once sync.Once
	err  error
}

func (s *ftpStream) Read(b []byte) (int, error)  { return s.conn.Read(b) }
func (s *ftpStream) Write(b []byte) (int, error) { return s.conn.Write(b) }

func (s *ftpStream) Close() error {
	s.once.Do(func() {
		s.err = s.f.finishData(s.conn)
		s.f.mu.Unlock()
	})
	return s.err
}

func (f *FTP) OpenRead(p string) (io.ReadCloser, error) {
	f.mu.Lock()
	conn, err := f.openData("RETR " + Normalise(p))
	if err != nil {
		f.mu.Unlock()
		return nil, f.wrap(i18n.T("fs.download", map[string]any{"path": p}), err)
	}
	return &ftpStream{f: f, conn: conn}, nil
}

func (f *FTP) OpenWrite(p string) (io.WriteCloser, error) {
	f.mu.Lock()
	conn, err := f.openData("STOR " + Normalise(p))
	if err != nil {
		f.mu.Unlock()
		return nil, f.wrap(i18n.T("fs.upload", map[string]any{"path": p}), err)
	}
	return &ftpStream{f: f, conn: conn}, nil
}

func (f *FTP) Realpath(p string) (string, error) {
	if p == "" {
		return f.home, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	p = Normalise(p)
	if _, _, err := f.cmd(250, "CWD %s", p); err != nil {
		if IsConnError(err) {
			return "", f.wrap(i18n.T("fs.list", map[string]any{"path": p}), err)
		}
		return p, nil
	}
	if pwd, err := f.pwd(); err == nil {
		return pwd, nil
	}
	return p, nil
}

func (f *FTP) Capabilities() Caps {
	return Caps{Chmod: true, Resume: true, Owner: true, Symlink: false}
}

func (f *FTP) Describe() string {
	return strings.ToUpper(f.scheme()) + " - " + f.cfg.Host
}

// ── listing parsers (port of FtpDriver.php) ────────────────────────────────

func parseMLSD(lines []string, dir string) []Entry {
	entries := make([]Entry, 0, len(lines))
	for _, line := range lines {
		factsText, name, ok := strings.Cut(line, " ")
		if !ok || name == "" || name == "." || name == ".." {
			continue
		}
		facts := map[string]string{}
		for _, fact := range strings.Split(factsText, ";") {
			key, value, ok := strings.Cut(fact, "=")
			if ok {
				facts[strings.ToLower(key)] = value
			}
		}
		kind := strings.ToLower(facts["type"])
		if kind == "cdir" || kind == "pdir" {
			continue
		}
		e := Entry{Name: name, Path: Join(dir, name), Type: "file"}
		switch {
		case kind == "dir":
			e.Type = "dir"
		case strings.Contains(kind, "symlink"):
			e.Type = "link"
		}
		if size, err := strconv.ParseInt(facts["size"], 10, 64); err == nil && e.Type != "dir" {
			e.Size = size
		}
		e.Mtime = parseMLSDTime(facts["modify"])
		if mode, err := strconv.ParseUint(facts["unix.mode"], 8, 32); err == nil {
			e.Perms = permsPtr(uint32(mode))
		}
		e.Owner = firstOf(facts["unix.owner"], facts["unix.ownername"], facts["unix.uid"])
		e.Group = firstOf(facts["unix.group"], facts["unix.groupname"], facts["unix.gid"])
		entries = append(entries, e)
	}
	return entries
}

func firstOf(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func parseMLSDTime(value string) int64 {
	if len(value) < 14 {
		return 0
	}
	t, err := time.Parse("20060102150405", value[:14])
	if err != nil {
		return 0
	}
	return t.Unix()
}

var (
	unixLineRe = regexp.MustCompile(`^([\-dlbcps])([rwxstST\-]{9})[+@.]?\s+(\d+)\s+(\S+)\s+(\S+)\s+(\d+)\s+(\w{3}\s+\d{1,2}\s+(?:\d{4}|\d{1,2}:\d{2}))\s+(.+)$`)
	dosLineRe  = regexp.MustCompile(`(?i)^(\d{2}-\d{2}-\d{2,4})\s+(\d{2}:\d{2}(?:AM|PM)?)\s+(<DIR>|\d+)\s+(.+)$`)
)

func parseList(lines []string, dir string) []Entry {
	var entries []Entry
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(strings.ToLower(line), "total ") {
			continue
		}
		e, ok := parseUnixLine(line, dir)
		if !ok {
			e, ok = parseDosLine(line, dir)
		}
		if ok && e.Name != "." && e.Name != ".." {
			entries = append(entries, e)
		}
	}
	return entries
}

func parseUnixLine(line, dir string) (Entry, bool) {
	m := unixLineRe.FindStringSubmatch(line)
	if m == nil {
		return Entry{}, false
	}
	name, target := m[8], ""
	if m[1] == "l" {
		if before, after, ok := strings.Cut(name, " -> "); ok {
			name, target = before, after
		}
	}
	e := Entry{Name: name, Path: Join(dir, name), Type: "file", Owner: m[4], Group: m[5], Target: target}
	switch m[1] {
	case "d":
		e.Type = "dir"
	case "l":
		e.Type = "link"
		base := target[strings.LastIndex(target, "/")+1:]
		e.TargetIsDir = target != "" && !strings.Contains(base, ".")
	}
	if e.Type != "dir" {
		e.Size, _ = strconv.ParseInt(m[6], 10, 64)
	}
	e.Mtime = parseListTime(m[7])
	e.Perms = permsPtr(rwxToMode(m[2]))
	return e, true
}

func parseDosLine(line, dir string) (Entry, bool) {
	m := dosLineRe.FindStringSubmatch(line)
	if m == nil {
		return Entry{}, false
	}
	name := strings.TrimSpace(m[4])
	e := Entry{Name: name, Path: Join(dir, name), Type: "file"}
	if strings.EqualFold(m[3], "<DIR>") {
		e.Type = "dir"
	} else {
		e.Size, _ = strconv.ParseInt(m[3], 10, 64)
	}
	for _, layout := range []string{"01-02-06 03:04PM", "01-02-2006 03:04PM", "01-02-06 15:04", "01-02-2006 15:04"} {
		if t, err := time.ParseInLocation(layout, m[1]+" "+strings.ToUpper(m[2]), time.Local); err == nil {
			e.Mtime = t.Unix()
			break
		}
	}
	return e, true
}

func rwxToMode(rwx string) uint32 {
	var mode uint32
	for group := 0; group < 3; group++ {
		var part uint32
		for i, bit := range []uint32{4, 2, 1} {
			c := rwx[group*3+i]
			if c == 'r' || c == 'w' || c == 'x' || c == 's' || c == 't' {
				part += bit
			}
		}
		mode = mode<<3 | part
	}
	return mode
}

func parseListTime(value string) int64 {
	fields := strings.Fields(value)
	if len(fields) != 3 {
		return 0
	}
	text := strings.Join(fields, " ")
	if strings.Contains(fields[2], ":") {
		now := time.Now()
		t, err := time.ParseInLocation("Jan 2 15:04 2006", text+" "+strconv.Itoa(now.Year()), time.Local)
		if err != nil {
			return 0
		}
		// "Jan 12 09:31" has no year: a future date means it was last year.
		if t.After(now.Add(24 * time.Hour)) {
			t = t.AddDate(-1, 0, 0)
		}
		return t.Unix()
	}
	t, err := time.ParseInLocation("Jan 2 2006", text, time.Local)
	if err != nil {
		return 0
	}
	return t.Unix()
}

func ftpQuote(p string) string {
	if strings.Contains(p, " ") {
		return `"` + p + `"`
	}
	return p
}
