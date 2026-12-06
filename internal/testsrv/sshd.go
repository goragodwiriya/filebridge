// Package testsrv runs a throwaway SSH server with SFTP and exec for tests.
package testsrv

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// SSHD is a listening test server.
type SSHD struct {
	Addr     string
	Port     int
	User     string
	Password string
	Exec     bool // allow "exec" requests (cp -a, rm -rf fast paths)

	latency atomic.Int64

	mu       sync.Mutex
	Sessions int      // SSH connections accepted
	Channels int      // SFTP subsystems opened
	Commands []string // exec requests run
	listener net.Listener
}

// StartSSHD listens on 127.0.0.1 and serves until the test ends.
func StartSSHD(t testing.TB, allowExec bool) *SSHD {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	s := &SSHD{User: "tester", Password: "secret", Exec: allowExec}
	config := &ssh.ServerConfig{
		PasswordCallback: func(meta ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			if meta.User() == s.User && string(pass) == s.Password {
				return nil, nil
			}
			return nil, fmt.Errorf("denied")
		},
	}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s.listener = listener
	s.Addr = "127.0.0.1"
	s.Port = listener.Addr().(*net.TCPAddr).Port
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			if d := time.Duration(s.latency.Load()); d > 0 {
				conn = newDelayConn(conn, d)
			}
			go s.serve(conn, config)
		}
	}()
	return s
}

// SetLatency delays everything the server sends from now on by d, like a
// link to a server far away. Connections already open keep their delay.
func (s *SSHD) SetLatency(d time.Duration) { s.latency.Store(int64(d)) }

// Ran reports how many exec requests contained fragment.
func (s *SSHD) Ran(fragment string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, c := range s.Commands {
		if strings.Contains(c, fragment) {
			n++
		}
	}
	return n
}

// Counts returns connections and SFTP channels opened so far.
func (s *SSHD) Counts() (int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Sessions, s.Channels
}

func (s *SSHD) serve(raw net.Conn, config *ssh.ServerConfig) {
	conn, chans, reqs, err := ssh.NewServerConn(raw, config)
	if err != nil {
		raw.Close()
		return
	}
	s.mu.Lock()
	s.Sessions++
	s.mu.Unlock()
	defer conn.Close()
	go ssh.DiscardRequests(reqs)
	for newChannel := range chans {
		if newChannel.ChannelType() != "session" {
			_ = newChannel.Reject(ssh.UnknownChannelType, "no")
			continue
		}
		channel, requests, err := newChannel.Accept()
		if err != nil {
			continue
		}
		go s.session(channel, requests)
	}
}

func (s *SSHD) session(channel ssh.Channel, requests <-chan *ssh.Request) {
	defer channel.Close()
	for req := range requests {
		switch req.Type {
		case "subsystem":
			if len(req.Payload) < 4 || string(req.Payload[4:]) != "sftp" {
				_ = req.Reply(false, nil)
				continue
			}
			_ = req.Reply(true, nil)
			s.mu.Lock()
			s.Channels++
			s.mu.Unlock()
			server, err := sftp.NewServer(channel)
			if err != nil {
				return
			}
			_ = server.Serve()
			return
		case "exec":
			if !s.Exec {
				_ = req.Reply(false, nil)
				continue
			}
			length := binary.BigEndian.Uint32(req.Payload[:4])
			command := string(req.Payload[4 : 4+length])
			_ = req.Reply(true, nil)
			s.mu.Lock()
			s.Commands = append(s.Commands, command)
			s.mu.Unlock()
			cmd := exec.Command("sh", "-c", command)
			cmd.Stdin = channel
			cmd.Stdout = channel
			cmd.Stderr = channel.Stderr()
			cmd.WaitDelay = 2 * time.Second
			err := cmd.Run()
			status := 0
			if err != nil {
				status = 1
				if exitErr, ok := err.(*exec.ExitError); ok {
					status = exitErr.ExitCode()
				}
			}
			payload := make([]byte, 4)
			binary.BigEndian.PutUint32(payload, uint32(status))
			_, _ = channel.SendRequest("exit-status", false, payload)
			return
		default:
			_ = req.Reply(false, nil)
		}
	}
	_, _ = io.Copy(io.Discard, channel)
}

// delayConn delivers every write after a fixed delay, in order, without
// limiting throughput - a delay line, not a slow link.
type delayConn struct {
	net.Conn
	queue chan delayed
	once  sync.Once
}

type delayed struct {
	at   time.Time
	data []byte
}

func newDelayConn(c net.Conn, latency time.Duration) net.Conn {
	d := &delayConn{Conn: c, queue: make(chan delayed, 4096)}
	go func() {
		for item := range d.queue {
			time.Sleep(time.Until(item.at.Add(latency)))
			if _, err := c.Write(item.data); err != nil {
				return
			}
		}
	}()
	return d
}

func (d *delayConn) Write(p []byte) (int, error) {
	d.queue <- delayed{at: time.Now(), data: append([]byte(nil), p...)}
	return len(p), nil
}

func (d *delayConn) Close() error {
	d.once.Do(func() { close(d.queue) })
	return d.Conn.Close()
}
