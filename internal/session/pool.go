// Package session keeps one live connection per saved site for as long as the
// app runs, so the second folder you open on a server costs one round trip
// instead of a fresh SSH handshake.
package session

import (
	"sync"
	"time"

	"github.com/goragodwiriya/filebridge/internal/config"
	"github.com/goragodwiriya/filebridge/internal/fsx"
)

// Lookup resolves a site id to its profile.
type Lookup func(id string) (config.Site, error)

// Pool holds the connections.
type Pool struct {
	lookup   Lookup
	settings func() config.Settings
	hostKeys *config.HostKeys

	mu      sync.Mutex
	entries map[string]*entry
	stop    chan struct{}
}

type entry struct {
	mu       sync.Mutex // serialises connecting, not use
	driver   fsx.Driver
	version  string // the profile's Updated stamp - an edit reconnects
	lastUsed time.Time
}

// New returns a pool and starts its idle reaper.
func New(lookup Lookup, settings func() config.Settings, hostKeys *config.HostKeys) *Pool {
	p := &Pool{lookup: lookup, settings: settings, hostKeys: hostKeys, entries: map[string]*entry{}, stop: make(chan struct{})}
	go p.reap()
	return p
}

// IdleTimeout closes connections nobody has used for this long.
const IdleTimeout = 15 * time.Minute

func (p *Pool) reap() {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-p.stop:
			return
		case <-ticker.C:
			p.mu.Lock()
			for id, e := range p.entries {
				if e.mu.TryLock() {
					if e.driver != nil && time.Since(e.lastUsed) > IdleTimeout {
						_ = e.driver.Close()
						e.driver = nil
						delete(p.entries, id)
					}
					e.mu.Unlock()
				}
			}
			p.mu.Unlock()
		}
	}
}

// Dial builds and connects a driver for site, outside the pool.
func (p *Pool) Dial(site config.Site) (fsx.Driver, error) {
	s := p.settings()
	timeout := time.Duration(site.Timeout) * time.Second
	if timeout <= 0 {
		timeout = time.Duration(s.Timeout) * time.Second
	}
	switch site.Protocol {
	case "local":
		start := site.RootPath
		if start == "" {
			start = s.LocalStart
		}
		return fsx.NewLocal(start), nil
	case "ftp", "ftps":
		return fsx.DialFTP(fsx.FTPConfig{
			Host: site.Host, Port: site.Port, User: site.Username, Password: site.Password,
			TLS: site.Protocol == "ftps", Passive: site.Passive, Timeout: timeout,
			StartPath: site.RootPath,
		})
	default:
		cfg := fsx.SFTPConfig{
			Host: site.Host, Port: site.Port, User: site.Username,
			Timeout: timeout, Keepalive: time.Duration(s.Keepalive) * time.Second,
			StartPath: site.RootPath, HostKeys: p.hostKeys, VerifyHostKey: s.VerifyHostKey,
		}
		if site.Auth == "key" {
			cfg.PrivateKey, cfg.Passphrase = site.PrivateKey, site.Passphrase
		} else {
			cfg.Password = site.Password
		}
		return fsx.DialSFTP(cfg)
	}
}

// Get returns the pooled driver for a site, connecting when needed.
func (p *Pool) Get(id string) (fsx.Driver, config.Site, error) {
	site, err := p.lookup(id)
	if err != nil {
		return nil, site, err
	}
	p.mu.Lock()
	e, ok := p.entries[id]
	if !ok {
		e = &entry{}
		p.entries[id] = e
	}
	p.mu.Unlock()

	e.mu.Lock()
	defer e.mu.Unlock()
	if e.driver != nil && e.version != site.Updated {
		_ = e.driver.Close()
		e.driver = nil
	}
	if e.driver != nil && time.Since(e.lastUsed) > time.Minute {
		// Servers drop idle sessions; find out now rather than mid-action.
		if pinger, ok := e.driver.(fsx.Pinger); ok && pinger.Ping() != nil {
			_ = e.driver.Close()
			e.driver = nil
		}
	}
	if e.driver == nil {
		driver, err := p.Dial(site)
		if err != nil {
			return nil, site, err
		}
		e.driver, e.version = driver, site.Updated
	}
	e.lastUsed = time.Now()
	return e.driver, site, nil
}

// Drop closes a site's pooled connection (after an edit, a delete or an error).
func (p *Pool) Drop(id string) {
	p.mu.Lock()
	e, ok := p.entries[id]
	delete(p.entries, id)
	p.mu.Unlock()
	if ok {
		e.mu.Lock()
		if e.driver != nil {
			_ = e.driver.Close()
			e.driver = nil
		}
		e.mu.Unlock()
	}
}

// Do runs fn on the site's driver, reconnecting once if the connection turns
// out to have died underneath it.
func (p *Pool) Do(id string, fn func(fsx.Driver, config.Site) error) error {
	driver, site, err := p.Get(id)
	if err != nil {
		return err
	}
	err = fn(driver, site)
	if err != nil && fsx.IsConnError(err) && id != config.LocalID {
		p.Drop(id)
		driver, site, dialErr := p.Get(id)
		if dialErr != nil {
			return dialErr
		}
		return fn(driver, site)
	}
	return err
}

// Lane opens an independent connection lane for bulk work on a site.
func (p *Pool) Lane(id string) (fsx.Driver, config.Site, error) {
	var lane fsx.Driver
	var profile config.Site
	err := p.Do(id, func(d fsx.Driver, site config.Site) error {
		profile = site
		forker, ok := d.(fsx.Forker)
		if !ok {
			var err error
			lane, err = p.Dial(site)
			return err
		}
		var err error
		lane, err = forker.Fork()
		return err
	})
	return lane, profile, err
}

// Close shuts every connection.
func (p *Pool) Close() {
	close(p.stop)
	p.mu.Lock()
	defer p.mu.Unlock()
	for id, e := range p.entries {
		if e.driver != nil {
			_ = e.driver.Close()
		}
		delete(p.entries, id)
	}
}
