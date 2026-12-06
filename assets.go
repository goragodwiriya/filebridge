package main

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"net/http"
	"strings"

	"github.com/wailsapp/wails/v2/pkg/options"

	"github.com/goragodwiriya/filebridge/internal/config"
	"github.com/goragodwiriya/filebridge/internal/fsx"
	"github.com/goragodwiriya/filebridge/internal/i18n"
)

// themeColours is the --surface token of each theme (tokens.css).
var themeColours = map[string]string{"dark": "#14171e", "light": "#ffffff"}

// newAssetHandler serves the page shell, the shared static assets and the
// image previews the viewer paints.
func newAssetHandler(app *App, files embed.FS) (http.Handler, error) {
	static, err := fs.Sub(files, "frontend")
	if err != nil {
		return nil, err
	}
	sprite, err := fs.ReadFile(files, "frontend/assets/icons/sprite.svg")
	if err != nil {
		return nil, err
	}
	page, err := template.New("index.html").Funcs(template.FuncMap{
		"t": func(key string) string { return i18n.T(key) },
	}).ParseFS(files, "frontend/index.html")
	if err != nil {
		return nil, err
	}
	fileServer := http.FileServer(http.FS(static))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/" || r.URL.Path == "/index.html":
			app.servePage(w, page, sprite)
		case r.URL.Path == "/fb/preview":
			app.servePreview(w, r)
		case strings.HasPrefix(r.URL.Path, "/assets/"):
			w.Header().Set("Cache-Control", "no-cache")
			fileServer.ServeHTTP(w, r)
		default:
			http.NotFound(w, r)
		}
	}), nil
}

// background is the window colour before the page paints, so a dark theme
// does not open with a white flash.
func (a *App) background() *options.RGBA {
	if a.store.Settings().Theme == "dark" {
		return &options.RGBA{R: 0x14, G: 0x17, B: 0x1e, A: 255}
	}
	return &options.RGBA{R: 255, G: 255, B: 255, A: 255}
}

func (a *App) servePage(w http.ResponseWriter, page *template.Template, sprite []byte) {
	theme := a.store.Settings().Theme
	if _, ok := themeColours[theme]; !ok {
		theme = "light"
	}
	bundle, _ := json.Marshal(map[string]any{
		"code":      i18n.Code(),
		"path":      "/",
		"languages": i18n.Languages(),
		"strings":   i18n.All(),
	})
	var out bytes.Buffer
	err := page.Execute(&out, map[string]any{
		"Lang":    i18n.Code(),
		"Theme":   theme,
		"Version": Version,
		"I18N":    template.JS(bundle),
		"Sprite":  template.HTML(sprite),
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(out.Bytes())
}

// servePreview streams one image for the viewer. Only the types an <img>
// can draw are served, with a policy that forbids anything else, so a file
// from a server can never run script inside the app.
func (a *App) servePreview(w http.ResponseWriter, r *http.Request) {
	siteID := r.URL.Query().Get("site")
	path := fsx.Normalise(r.URL.Query().Get("path"))
	contentType := fsx.InlineType(fsx.Name(path))
	if contentType == "" {
		http.Error(w, "not an image", http.StatusUnsupportedMediaType)
		return
	}
	var reader io.ReadCloser
	var size int64 = -1
	err := a.pool.Do(siteID, func(d fsx.Driver, _ config.Site) error {
		if entry, err := d.Stat(path); err == nil && entry != nil {
			size = entry.Size
		}
		var err error
		reader, err = d.OpenRead(path)
		return err
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	defer reader.Close()
	h := w.Header()
	h.Set("Content-Type", contentType)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src data:; sandbox")
	h.Set("Cache-Control", "private, max-age=300")
	if size >= 0 {
		h.Set("Content-Length", fmt.Sprint(size))
	}
	_, _ = io.Copy(w, reader)
}

func humanBytes(n int64) string {
	units := []string{"B", "KB", "MB", "GB", "TB"}
	value := float64(n)
	i := 0
	for value >= 1024 && i < len(units)-1 {
		value /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d B", n)
	}
	return fmt.Sprintf("%.1f %s", value, units[i])
}
