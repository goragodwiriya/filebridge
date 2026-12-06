// Package config keeps the desktop app's state in the user's config folder
// (~/.config/filebridge on Linux): settings, saved connections, the key that
// encrypts their secrets, and pinned SSH host keys.
package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
)

// Settings is settings.json. The file is plain JSON and safe to edit by hand.
type Settings struct {
	Language        string `json:"language"`        // auto | en | th
	Theme           string `json:"theme"`           // dark | light
	ShowHidden      bool   `json:"showHidden"`      //
	TransferWorkers int    `json:"transferWorkers"` // files in flight per job when a connection sets 0
	MaxEditSize     int64  `json:"maxEditSize"`     // largest file the text editor opens
	Timeout         int    `json:"timeout"`         // default connection timeout, seconds
	Keepalive       int    `json:"keepalive"`       // seconds between SSH keepalives
	VerifyHostKey   bool   `json:"verifyHostKey"`   // trust-on-first-use pinning
	JobRetention    int    `json:"jobRetention"`    // seconds to keep finished jobs
	LocalStart      string `json:"localStart"`      // folder the local panel opens in; "" = home
}

// Defaults for a fresh install.
func Defaults() Settings {
	return Settings{
		Language:        "auto",
		Theme:           "light",
		ShowHidden:      true,
		TransferWorkers: 4,
		MaxEditSize:     2 << 20,
		Timeout:         20,
		Keepalive:       30,
		VerifyHostKey:   true,
		JobRetention:    86400,
	}
}

// Store is the config folder.
type Store struct {
	Dir string

	mu       sync.Mutex
	settings Settings
}

// Open creates the folder (0700) and loads settings.json over the defaults.
func Open(dir string) (*Store, error) {
	if dir == "" {
		base, err := os.UserConfigDir()
		if err != nil {
			return nil, err
		}
		dir = filepath.Join(base, "filebridge")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &Store{Dir: dir, settings: Defaults()}
	raw, err := os.ReadFile(s.path("settings.json"))
	if err == nil {
		if err := json.Unmarshal(raw, &s.settings); err != nil {
			return nil, err
		}
	} else if errors.Is(err, os.ErrNotExist) {
		_ = s.saveLocked()
	}
	if s.settings.TransferWorkers < 1 {
		s.settings.TransferWorkers = 1
	}
	return s, nil
}

func (s *Store) path(name string) string { return filepath.Join(s.Dir, name) }

// Settings returns a copy of the current settings.
func (s *Store) Settings() Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.settings
}

// Update applies change and writes settings.json.
func (s *Store) Update(change func(*Settings)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	change(&s.settings)
	return s.saveLocked()
}

func (s *Store) saveLocked() error {
	raw, err := json.MarshalIndent(s.settings, "", "    ")
	if err != nil {
		return err
	}
	return WriteFileAtomic(s.path("settings.json"), raw, 0o600)
}

// WriteFileAtomic writes through a temporary file and a rename, so a crash
// never leaves half a document behind.
func WriteFileAtomic(name string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(name), "."+filepath.Base(name)+".*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	_ = os.Chmod(tmp.Name(), perm)
	return os.Rename(tmp.Name(), name)
}
