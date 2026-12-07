package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/user"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/pkg/browser"
	"github.com/wailsapp/wails/v2/pkg/runtime"

	"github.com/goragodwiriya/filebridge/internal/config"
	"github.com/goragodwiriya/filebridge/internal/fsx"
	"github.com/goragodwiriya/filebridge/internal/i18n"
	"github.com/goragodwiriya/filebridge/internal/session"
	"github.com/goragodwiriya/filebridge/internal/transfer"
)

// App is the one object the page talks to: every request from the interface
// is Call(action, payload), answered with JSON-friendly data or an error.
type App struct {
	ctx           context.Context
	store         *config.Store
	crypto        *config.Crypto
	sites         *config.Sites
	hostKeys      *config.HostKeys
	pool          *session.Pool
	jobs          *transfer.Manager
	user          string
	folderMu      sync.Mutex
	pendingFolder string
}

// NewApp opens the config folder and wires the services together.
func NewApp(configDir string) (*App, error) {
	store, err := config.Open(configDir)
	if err != nil {
		return nil, err
	}
	language := store.Settings().Language
	if !i18n.Supports(language) {
		language = i18n.Detect()
	}
	i18n.Set(language)

	crypto, err := config.LoadCrypto(store.KeyFile())
	if err != nil {
		return nil, err
	}
	a := &App{store: store, crypto: crypto, user: currentUser()}
	a.hostKeys = config.NewHostKeys(store.HostKeysFile())
	a.sites = config.NewSites(store.SitesFile(), crypto, func() config.Site {
		return config.Local(store.Settings().LocalStart)
	})
	a.pool = session.New(a.sites.Find, store.Settings, a.hostKeys)
	a.jobs = transfer.NewManager(a.pool, a.sites, store.Settings, store.JobsFile(), a.user)
	a.jobs.OnChange(func() {
		if a.ctx != nil {
			runtime.EventsEmit(a.ctx, "jobs")
		}
	})
	return a, nil
}

func currentUser() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		name := u.Username
		if i := strings.LastIndex(name, `\`); i >= 0 {
			name = name[i+1:] // DOMAIN\user on Windows
		}
		return name
	}
	return "user"
}

func (a *App) startup(ctx context.Context) {
	a.folderMu.Lock()
	defer a.folderMu.Unlock()
	a.ctx = ctx
}

func (a *App) activate(folder string) {
	a.folderMu.Lock()
	if folder != "" {
		a.pendingFolder = folder
	}
	ctx := a.ctx
	a.folderMu.Unlock()
	if ctx != nil {
		runtime.WindowUnminimise(ctx)
		runtime.WindowShow(ctx)
		if folder != "" {
			runtime.EventsEmit(ctx, "open-folder")
		}
	}
}

func (a *App) takeFolder() string {
	a.folderMu.Lock()
	defer a.folderMu.Unlock()
	folder := a.pendingFolder
	a.pendingFolder = ""
	return folder
}

func (a *App) shutdown(context.Context) {
	a.jobs.Shutdown()
	a.pool.Close()
}

// beforeClose asks before quitting while a transfer is still running.
func (a *App) beforeClose(ctx context.Context) bool {
	active := a.jobs.Active()
	if active == 0 {
		return false
	}
	choice, err := runtime.MessageDialog(ctx, runtime.MessageDialogOptions{
		Type:          runtime.QuestionDialog,
		Title:         "FileBridge",
		Message:       i18n.T("desktop.quit_running", map[string]any{"count": active}),
		Buttons:       []string{i18n.T("desktop.quit"), i18n.T("common.cancel")},
		DefaultButton: i18n.T("common.cancel"),
		CancelButton:  i18n.T("common.cancel"),
	})
	if err != nil {
		return false
	}
	return choice != i18n.T("desktop.quit") && choice != "Yes" && choice != "Ok"
}

// args is a decoded payload with typed accessors.
type args map[string]any

func (p args) str(key string) string {
	switch v := p[key].(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	return ""
}

func (p args) strings(key string) []string {
	var out []string
	if list, ok := p[key].([]any); ok {
		for _, item := range list {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}

func (p args) obj(key string) map[string]any {
	if m, ok := p[key].(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

// Call is the single entry point the page uses.
func (a *App) Call(action string, payload map[string]any) (any, error) {
	p := args(payload)
	switch action {
	case "app.state":
		return a.appState()
	case "app.takeFolder":
		return a.takeFolder(), nil
	case "app.language":
		return a.setLanguage(p.str("code"))
	case "app.theme":
		theme := p.str("theme")
		if theme != "dark" && theme != "light" {
			return nil, errors.New("unknown theme: " + theme)
		}
		return true, a.store.Update(func(s *config.Settings) { s.Theme = theme })
	case "app.pickFolder":
		return a.pickFolder(p.str("title"))
	case "app.pickFiles":
		return a.pickFiles(p.str("title"))
	case "app.openConfig":
		return true, browser.OpenFile(a.store.Dir)
	case "site.list":
		return a.siteList()
	case "site.save":
		return a.siteSave(p.obj("site"))
	case "site.delete":
		return a.siteDelete(p.str("id"))
	case "site.test":
		return a.siteTest(p.obj("site"))
	case "hostkey.forget":
		port, _ := strconv.Atoi(p.str("port"))
		if port == 0 {
			port = 22
		}
		a.hostKeys.Forget(p.str("host"), port)
		return true, nil
	case "fs.list":
		return a.fsList(p.str("site"), p.str("path"))
	case "fs.mkdir":
		return a.fsMkdir(p.str("site"), p.str("path"), p.str("name"))
	case "fs.rename":
		return a.fsRename(p.str("site"), p.str("path"), p.str("name"))
	case "fs.delete":
		return a.fsDelete(p.str("site"), p.strings("paths"))
	case "fs.chmod":
		return a.fsChmod(p.str("site"), p.strings("paths"), p.str("mode"))
	case "fs.read":
		return a.fsRead(p.str("site"), p.str("path"))
	case "fs.write":
		return a.fsWrite(p.str("site"), p.str("path"), p.str("content"))
	case "fs.open":
		return a.fsOpen(p.str("site"), p.str("path"))
	case "transfer.enqueue":
		var req transfer.Request
		raw, _ := json.Marshal(payload)
		_ = json.Unmarshal(raw, &req)
		job, err := a.jobs.Enqueue(req)
		if err != nil {
			return nil, err
		}
		return map[string]any{"job": job.Client()}, nil
	case "transfer.list":
		return map[string]any{"jobs": a.jobs.List()}, nil
	case "transfer.cancel":
		return true, a.jobs.Cancel(p.str("id"))
	case "transfer.retry":
		job, err := a.jobs.Retry(p.str("id"))
		if err != nil {
			return nil, err
		}
		return map[string]any{"job": job.Client()}, nil
	case "transfer.clear":
		return map[string]any{"cleared": a.jobs.Clear()}, nil
	}
	return nil, errors.New(i18n.T("err.unknown_action", map[string]any{"action": action}))
}

// ── state ───────────────────────────────────────────────────────────────────

func (a *App) appState() (any, error) {
	s := a.store.Settings()
	sites, err := a.siteList()
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"appName": "FileBridge",
		"version": Version,
		"user":    a.user,
		"settings": map[string]any{
			"language":        i18n.Code(),
			"theme":           s.Theme,
			"showHidden":      s.ShowHidden,
			"maxEditSize":     s.MaxEditSize,
			"transferWorkers": s.TransferWorkers,
		},
		"configDir": a.store.Dir,
		"sites":     sites,
	}, nil
}

func (a *App) setLanguage(code string) (any, error) {
	if !i18n.Supports(code) {
		return nil, errors.New("unsupported language: " + code)
	}
	i18n.Set(code)
	return true, a.store.Update(func(s *config.Settings) { s.Language = code })
}

func (a *App) pickFolder(title string) (any, error) {
	dir, err := runtime.OpenDirectoryDialog(a.ctx, runtime.OpenDialogOptions{Title: title, CanCreateDirectories: true})
	if err != nil || dir == "" {
		return "", err
	}
	return fsx.AppPath(dir), nil
}

func (a *App) pickFiles(title string) (any, error) {
	files, err := runtime.OpenMultipleFilesDialog(a.ctx, runtime.OpenDialogOptions{Title: title})
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(files))
	for _, f := range files {
		out = append(out, fsx.AppPath(f))
	}
	return out, nil
}

// ── sites ───────────────────────────────────────────────────────────────────

func (a *App) siteList() ([]map[string]any, error) {
	all, err := a.sites.All()
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, len(all))
	for i, site := range all {
		out[i] = site.Client()
	}
	return out, nil
}

func (a *App) siteSave(input map[string]any) (any, error) {
	site, err := a.sites.Save(config.SiteFromInput(input))
	if err != nil {
		return nil, err
	}
	a.pool.Drop(site.ID)
	list, err := a.siteList()
	return map[string]any{"site": site.Client(), "sites": list}, err
}

func (a *App) siteDelete(id string) (any, error) {
	if err := a.sites.Delete(id); err != nil {
		return nil, err
	}
	a.pool.Drop(id)
	list, err := a.siteList()
	return map[string]any{"sites": list}, err
}

func (a *App) siteTest(input map[string]any) (any, error) {
	site := config.SiteFromInput(input)
	// A saved profile can be tested without resending its secrets.
	if site.ID != "" && site.Password == "" && site.PrivateKey == "" {
		if stored, err := a.sites.Find(site.ID); err == nil {
			site.Password, site.PrivateKey, site.Passphrase = stored.Password, stored.PrivateKey, stored.Passphrase
		}
	}
	started := nowMillis()
	driver, err := a.pool.Dial(site)
	if err != nil {
		return nil, err
	}
	defer driver.Close()
	home := driver.Home()
	list, err := driver.List(context.Background(), home)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"message": driver.Describe(),
		"home":    home,
		"items":   len(list),
		"ms":      nowMillis() - started,
	}, nil
}

// ── files ───────────────────────────────────────────────────────────────────

func (a *App) fsList(siteID, path string) (any, error) {
	var result map[string]any
	err := a.pool.Do(siteID, func(d fsx.Driver, _ config.Site) error {
		var err error
		if path == "" {
			path = d.Home()
		} else if path, err = d.Realpath(path); err != nil {
			return err
		}
		entries, err := d.List(context.Background(), path)
		if err != nil {
			return err
		}
		rows := make([]map[string]any, len(entries))
		var files, folders, bytes int64
		for i := range entries {
			rows[i] = entries[i].Client()
			if entries[i].IsDir() {
				folders++
			} else {
				files++
				bytes += entries[i].Size
			}
		}
		result = map[string]any{
			"site": siteID, "path": path, "parent": fsx.Parent(path), "home": d.Home(),
			"entries": rows, "capabilities": d.Capabilities(), "description": d.Describe(),
			"roots":  []string{},
			"totals": map[string]any{"files": files, "folders": folders, "bytes": bytes},
		}
		return nil
	})
	return result, err
}

func (a *App) fsMkdir(siteID, dir, name string) (any, error) {
	name = fsx.SafeName(name)
	if name == "" {
		return nil, errors.New(i18n.T("err.folder_name"))
	}
	target := fsx.Join(dir, name)
	return map[string]any{"path": target}, a.pool.Do(siteID, func(d fsx.Driver, _ config.Site) error {
		return d.Mkdir(target)
	})
}

func (a *App) fsRename(siteID, from, name string) (any, error) {
	name = fsx.SafeName(name)
	if name == "" {
		return nil, errors.New(i18n.T("err.name_required"))
	}
	to := fsx.Join(fsx.Parent(from), name)
	if to == fsx.Normalise(from) {
		return map[string]any{"path": to}, nil
	}
	return map[string]any{"path": to}, a.pool.Do(siteID, func(d fsx.Driver, _ config.Site) error {
		return d.Rename(from, to)
	})
}

func (a *App) fsDelete(siteID string, paths []string) (any, error) {
	var failed []map[string]string
	done := 0
	err := a.pool.Do(siteID, func(d fsx.Driver, _ config.Site) error {
		failed, done = nil, 0
		for _, raw := range paths {
			p := fsx.Normalise(raw)
			if p == "/" {
				failed = append(failed, map[string]string{"path": p, "error": i18n.T("err.delete_root")})
				continue
			}
			entry, err := d.Stat(p)
			if err == nil {
				err = d.Delete(p, entry != nil && entry.IsDir() && entry.Type != "link")
			}
			if err != nil {
				if fsx.IsConnError(err) && done == 0 && len(failed) == 0 {
					return err // let the pool reconnect and start over
				}
				failed = append(failed, map[string]string{"path": p, "error": err.Error()})
				continue
			}
			done++
		}
		return nil
	})
	if failed == nil {
		failed = []map[string]string{}
	}
	return map[string]any{"deleted": done, "failed": failed}, err
}

var octalRe = regexp.MustCompile(`^[0-7]{3,4}$`)

func (a *App) fsChmod(siteID string, paths []string, mode string) (any, error) {
	if !octalRe.MatchString(mode) {
		return nil, errors.New(i18n.T("err.perm_format"))
	}
	value, _ := strconv.ParseUint(mode, 8, 32)
	applied := 0
	err := a.pool.Do(siteID, func(d fsx.Driver, _ config.Site) error {
		applied = 0
		for _, p := range paths {
			if err := d.Chmod(fsx.Normalise(p), uint32(value)); err != nil {
				return err
			}
			applied++
		}
		return nil
	})
	return map[string]any{"applied": applied}, err
}

func (a *App) fsRead(siteID, path string) (any, error) {
	limit := a.store.Settings().MaxEditSize
	tooLarge := errors.New(i18n.T("err.too_large", map[string]any{"limit": humanBytes(limit)}))
	var content []byte
	err := a.pool.Do(siteID, func(d fsx.Driver, _ config.Site) error {
		if entry, err := d.Stat(path); err == nil && entry != nil && entry.Size > limit {
			return tooLarge
		}
		r, err := d.OpenRead(path)
		if err != nil {
			return err
		}
		content, err = io.ReadAll(io.LimitReader(r, limit+1))
		closeErr := r.Close()
		if err == nil && int64(len(content)) <= limit {
			err = closeErr
			if errors.Is(err, io.EOF) {
				err = nil
			}
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	if int64(len(content)) > limit {
		return nil, tooLarge
	}
	return map[string]any{
		"path": path, "content": string(content), "size": len(content),
		"language": fsx.Ext(fsx.Name(path)), "binary": !utf8.Valid(content),
	}, nil
}

func (a *App) fsWrite(siteID, path, content string) (any, error) {
	err := a.pool.Do(siteID, func(d fsx.Driver, _ config.Site) error {
		w, err := d.OpenWrite(path)
		if err != nil {
			return err
		}
		if _, err := io.WriteString(w, content); err != nil {
			w.Close()
			return err
		}
		return w.Close()
	})
	return map[string]any{"path": path, "size": len(content)}, err
}

// fsOpen hands a file on this computer to its default application.
func (a *App) fsOpen(siteID, path string) (any, error) {
	if siteID != config.LocalID {
		return nil, errors.New(i18n.T("desktop.open_remote"))
	}
	return true, browser.OpenFile(fsx.OSPath(fsx.Normalise(path)))
}
