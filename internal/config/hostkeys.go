package config

import (
	"crypto/subtle"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"sync"
)

// HostKeys is trust-on-first-use pinning of SSH host keys, kept in
// known_hosts.json keyed "host:port:ALGO".
type HostKeys struct {
	file string
	mu   sync.Mutex
}

// NewHostKeys binds the store to a file.
func NewHostKeys(file string) *HostKeys { return &HostKeys{file: file} }

func (h *HostKeys) all() map[string]string {
	out := map[string]string{}
	if raw, err := os.ReadFile(h.file); err == nil {
		_ = json.Unmarshal(raw, &out)
	}
	return out
}

func (h *HostKeys) write(all map[string]string) {
	raw, _ := json.MarshalIndent(all, "", "    ")
	_ = WriteFileAtomic(h.file, raw, 0o600)
}

func key(host string, port int, algo string) string {
	return strings.ToLower(host) + ":" + strconv.Itoa(port) + ":" + algo
}

func algoOf(fingerprint string) string {
	prefix, _, ok := strings.Cut(fingerprint, ":")
	if !ok {
		return "UNKNOWN"
	}
	return strings.ToUpper(prefix)
}

// Verify pins an unknown key and compares a known one.
func (h *HostKeys) Verify(host string, port int, fingerprint string) (string, string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	all := h.all()
	k := key(host, port, algoOf(fingerprint))
	known, ok := all[k]
	if !ok {
		all[k] = fingerprint
		h.write(all)
		return "new", ""
	}
	if subtle.ConstantTimeCompare([]byte(known), []byte(fingerprint)) == 1 {
		return "match", known
	}
	return "changed", known
}

// Forget drops every pinned digest for a host.
func (h *HostKeys) Forget(host string, port int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	prefix := strings.ToLower(host) + ":" + strconv.Itoa(port) + ":"
	all := h.all()
	for k := range all {
		if strings.HasPrefix(k, prefix) {
			delete(all, k)
		}
	}
	h.write(all)
}
