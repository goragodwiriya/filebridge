package config

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/goragodwiriya/filebridge/internal/i18n"
)

// LocalID is the built-in connection to this computer.
const LocalID = "local"

// Site is a saved connection profile. Secrets are
// plaintext in memory; the repository encrypts them on disk.
type Site struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Protocol   string `json:"protocol"` // sftp | ftp | ftps | local
	Host       string `json:"host"`
	Port       int    `json:"port"`
	Username   string `json:"username"`
	Auth       string `json:"auth"` // password | key
	Password   string `json:"password"`
	PrivateKey string `json:"privateKey"`
	Passphrase string `json:"passphrase"`
	RootPath   string `json:"rootPath"`
	Passive    bool   `json:"passive"`
	Timeout    int    `json:"timeout"`
	Workers    int    `json:"workers"`
	Colour     string `json:"colour"`
	Created    string `json:"created"`
	Updated    string `json:"updated"`
}

// Local is the built-in "This computer" connection.
func Local(start string) Site {
	return Site{
		ID: LocalID, Name: i18n.T("site.local_name"), Protocol: "local",
		Host: "localhost", Colour: "#22c55e", RootPath: start, Passive: true,
	}
}

var colourRe = regexp.MustCompile(`(?i)^#[0-9a-f]{6}$`)

// DefaultPort for a protocol.
func DefaultPort(protocol string) int {
	switch protocol {
	case "ftp", "ftps":
		return 21
	case "local":
		return 0
	}
	return 22
}

// SiteFromInput normalises a profile the page sent.
func SiteFromInput(in map[string]any) Site {
	str := func(key string) string {
		if v, ok := in[key].(string); ok {
			return v
		}
		return ""
	}
	num := func(key string, fallback int) int {
		switch v := in[key].(type) {
		case float64:
			return int(v)
		case int:
			return v
		}
		return fallback
	}
	s := Site{
		ID:         str("id"),
		Name:       strings.TrimSpace(str("name")),
		Protocol:   str("protocol"),
		Host:       strings.TrimSpace(str("host")),
		Username:   strings.TrimSpace(str("username")),
		Auth:       "password",
		Password:   str("password"),
		PrivateKey: str("privateKey"),
		Passphrase: str("passphrase"),
		RootPath:   strings.TrimSpace(str("rootPath")),
		Passive:    true,
		Colour:     str("colour"),
		Created:    str("created"),
		Updated:    str("updated"),
	}
	switch s.Protocol {
	case "sftp", "ftp", "ftps", "local":
	default:
		s.Protocol = "sftp"
	}
	if str("auth") == "key" {
		s.Auth = "key"
	}
	if v, ok := in["passive"].(bool); ok {
		s.Passive = v
	}
	s.Port = num("port", 0)
	if s.Port <= 0 || s.Port > 65535 {
		s.Port = DefaultPort(s.Protocol)
	}
	s.Timeout = max(5, num("timeout", 20))
	s.Workers = min(16, max(0, num("workers", 0)))
	if !colourRe.MatchString(s.Colour) {
		s.Colour = "#6366f1"
	}
	return s
}

// Client is the safe projection for the page - never carries a secret.
func (s Site) Client() map[string]any {
	label := "local"
	if s.Protocol != "local" {
		label = strings.ToUpper(s.Protocol) + " · " + s.Username + "@" + s.Host
	}
	return map[string]any{
		"id": s.ID, "name": s.Name, "protocol": s.Protocol, "host": s.Host,
		"port": s.Port, "username": s.Username, "auth": s.Auth,
		"hasPassword": s.Password != "", "hasKey": s.PrivateKey != "",
		"rootPath": s.RootPath, "passive": s.Passive, "timeout": s.Timeout,
		"workers": s.Workers, "colour": s.Colour,
		"label": label,
	}
}

// Sites is sites.json with the three secret fields encrypted at rest.
type Sites struct {
	file   string
	crypto *Crypto
	local  func() Site
	mu     sync.Mutex
}

// NewSites binds the repository to a file and key.
func NewSites(file string, crypto *Crypto, local func() Site) *Sites {
	return &Sites{file: file, crypto: crypto, local: local}
}

// SitesFile is where a store keeps its connections.
func (s *Store) SitesFile() string { return s.path("sites.json") }

// KeyFile is where a store keeps its secret key.
func (s *Store) KeyFile() string { return s.path("secret.key") }

// HostKeysFile is where pinned host keys live.
func (s *Store) HostKeysFile() string { return s.path("known_hosts.json") }

// JobsFile keeps the transfer history between runs.
func (s *Store) JobsFile() string { return s.path("jobs.json") }

func (r *Sites) read() ([]map[string]any, error) {
	raw, err := os.ReadFile(r.file)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var rows []map[string]any
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, err
	}
	return rows, nil
}

func (r *Sites) write(rows []map[string]any) error {
	if rows == nil {
		rows = []map[string]any{}
	}
	raw, err := json.MarshalIndent(rows, "", "    ")
	if err != nil {
		return err
	}
	if err := WriteFileAtomic(r.file, raw, 0o600); err != nil {
		return errors.New(i18n.T("err.write_sites", map[string]any{"file": r.file}))
	}
	return nil
}

var secretFields = []string{"password", "privateKey", "passphrase"}

func (r *Sites) decode(row map[string]any, crypto *Crypto) (Site, error) {
	for _, field := range secretFields {
		value, _ := row[field].(string)
		plain, err := crypto.Decrypt(value)
		if err != nil {
			return Site{}, err
		}
		row[field] = plain
	}
	site := SiteFromInput(row)
	return site, nil
}

// All returns the local site first, then the saved ones in file order.
func (r *Sites) All() ([]Site, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rows, err := r.read()
	if err != nil {
		return nil, err
	}
	sites := []Site{r.local()}
	for _, row := range rows {
		site, err := r.decode(row, r.crypto)
		if err != nil {
			return nil, err
		}
		if site.ID != "" && site.ID != LocalID {
			sites = append(sites, site)
		}
	}
	return sites, nil
}

// Find returns the site with id.
func (r *Sites) Find(id string) (Site, error) {
	if id == LocalID {
		return r.local(), nil
	}
	all, err := r.All()
	if err != nil {
		return Site{}, err
	}
	for _, site := range all {
		if site.ID == id {
			return site, nil
		}
	}
	return Site{}, errors.New(i18n.T("err.unknown_site", map[string]any{"id": id}))
}

// Save validates and stores a profile. Empty secrets keep the stored ones -
// the page never receives them back.
func (r *Sites) Save(in Site) (Site, error) {
	if in.ID == LocalID {
		return Site{}, errors.New(i18n.T("err.local_readonly"))
	}
	if in.Name == "" {
		return Site{}, errors.New(i18n.T("err.site_name"))
	}
	if in.Protocol != "local" && in.Host == "" {
		return Site{}, errors.New(i18n.T("err.site_host"))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	rows, err := r.read()
	if err != nil {
		return Site{}, err
	}
	now := time.Now().Format(time.RFC3339)
	existing := -1
	for i, row := range rows {
		if id, _ := row["id"].(string); id == in.ID && in.ID != "" {
			existing = i
			break
		}
	}
	if existing < 0 {
		in.ID = newID()
		in.Created = now
	} else {
		stored, err := r.decode(cloneRow(rows[existing]), r.crypto)
		if err != nil {
			return Site{}, err
		}
		if in.Password == "" {
			in.Password = stored.Password
		}
		if in.PrivateKey == "" {
			in.PrivateKey = stored.PrivateKey
		}
		if in.Passphrase == "" {
			in.Passphrase = stored.Passphrase
		}
		in.Created = stored.Created
		if in.Created == "" {
			in.Created = now
		}
	}
	in.Updated = now
	record, err := r.encode(in, r.crypto)
	if err != nil {
		return Site{}, err
	}
	if existing < 0 {
		rows = append(rows, record)
	} else {
		rows[existing] = record
	}
	return in, r.write(rows)
}

func (r *Sites) encode(site Site, crypto *Crypto) (map[string]any, error) {
	raw, _ := json.Marshal(site)
	var record map[string]any
	_ = json.Unmarshal(raw, &record)
	for _, field := range secretFields {
		sealed, err := crypto.Encrypt(record[field].(string))
		if err != nil {
			return nil, err
		}
		record[field] = sealed
	}
	return record, nil
}

// Delete removes a saved profile.
func (r *Sites) Delete(id string) error {
	if id == LocalID {
		return errors.New(i18n.T("err.local_undeletable"))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	rows, err := r.read()
	if err != nil {
		return err
	}
	kept := rows[:0]
	for _, row := range rows {
		if rid, _ := row["id"].(string); rid != id {
			kept = append(kept, row)
		}
	}
	return r.write(kept)
}

func cloneRow(row map[string]any) map[string]any {
	out := make(map[string]any, len(row))
	for k, v := range row {
		out[k] = v
	}
	return out
}

func newID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
