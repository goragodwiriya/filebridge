// FileBridge: a two-panel file manager for this computer and SFTP, FTP and
// FTPS servers. The interface is plain HTML, CSS and JavaScript in frontend/,
// shown in the system webview by Wails; everything else is Go.
package main

import (
	"embed"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"time"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/linux"

	"github.com/goragodwiriya/filebridge/internal/i18n"
)

// Version is stamped at build time (-ldflags "-X main.Version=...").
var Version = "dev"

//go:embed all:frontend
var files embed.FS

func main() {
	configDir := flag.String("config", "", "config folder (default: the user config dir/filebridge)")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println("FileBridge", Version)
		return
	}

	langs, _ := fs.Sub(files, "frontend/lang")
	if err := i18n.Load(langs); err != nil {
		fail(err)
	}

	app, err := NewApp(*configDir)
	if err != nil {
		fail(err)
	}
	handler, err := newAssetHandler(app, files)
	if err != nil {
		fail(err)
	}

	icon, _ := files.ReadFile("frontend/assets/icons/icon-512.png")
	err = wails.Run(&options.App{
		Title:     "FileBridge",
		Width:     1360,
		Height:    860,
		MinWidth:  720,
		MinHeight: 480,
		AssetServer: &assetserver.Options{
			Handler: handler,
		},
		BackgroundColour: app.background(),
		OnStartup:        app.startup,
		OnBeforeClose:    app.beforeClose,
		OnShutdown:       app.shutdown,
		Bind:             []interface{}{app},
		DragAndDrop: &options.DragAndDrop{
			EnableFileDrop:     true,
			DisableWebViewDrop: false,
		},
		Linux: &linux.Options{
			Icon:                icon,
			WindowIsTranslucent: false,
			WebviewGpuPolicy:    linux.WebviewGpuPolicyOnDemand,
			ProgramName:         "filebridge",
		},
	})
	if err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "filebridge:", err)
	os.Exit(1)
}

func nowMillis() int64 { return time.Now().UnixMilli() }
