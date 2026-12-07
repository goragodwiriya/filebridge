// FileBridge: a two-panel file manager for this computer and SFTP, FTP and
// FTPS servers. The interface is plain HTML, CSS and JavaScript in frontend/,
// shown in the system webview by Wails; everything else is Go.
package main

import (
	"crypto/sha256"
	"embed"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/linux"

	"github.com/goragodwiriya/filebridge/internal/fsx"
	"github.com/goragodwiriya/filebridge/internal/i18n"
)

// Version is stamped at build time (-ldflags "-X main.Version=...").
var Version = "dev"

//go:embed all:frontend
var files embed.FS

type launchOptions struct {
	configDir string
	version   bool
	folder    string
}

func parseLaunch(args []string, cwd string) (launchOptions, error) {
	var launch launchOptions
	flags := flag.NewFlagSet("filebridge", flag.ContinueOnError)
	flags.StringVar(&launch.configDir, "config", "", "config folder (default: the user config dir/filebridge)")
	flags.BoolVar(&launch.version, "version", false, "print the version and exit")
	if err := flags.Parse(args); err != nil {
		return launch, err
	}
	if flags.NArg() > 1 {
		return launch, fmt.Errorf("expected at most one folder")
	}
	if flags.NArg() == 1 {
		path := flags.Arg(0)
		if !filepath.IsAbs(path) {
			path = filepath.Join(cwd, path)
		}
		path, err := filepath.Abs(path)
		if err != nil {
			return launch, err
		}
		info, err := os.Stat(path)
		if err != nil {
			return launch, err
		}
		if !info.IsDir() {
			return launch, fmt.Errorf("%q is not a folder", path)
		}
		launch.folder = fsx.AppPath(path)
		if filepath.Clean(fsx.OSPath(launch.folder)) != path && runtime.GOOS != "windows" {
			return launch, fmt.Errorf("cannot represent folder %q in FileBridge", path)
		}
	}
	return launch, nil
}

func main() {
	launch, err := parseLaunch(os.Args[1:], "")
	if err == flag.ErrHelp {
		return
	}
	if err != nil {
		fail(err)
	}
	if launch.version {
		fmt.Println("FileBridge", Version)
		return
	}

	langs, _ := fs.Sub(files, "frontend/lang")
	if err := i18n.Load(langs); err != nil {
		fail(err)
	}

	app, err := NewApp(launch.configDir)
	if err != nil {
		fail(err)
	}
	handler, err := newAssetHandler(app, files)
	if err != nil {
		fail(err)
	}

	app.pendingFolder = launch.folder
	var lock *options.SingleInstanceLock
	if runtime.GOOS == "linux" {
		// Separate config profiles keep their own windows and transfer queues.
		profile, err := filepath.Abs(app.store.Dir)
		if err != nil {
			fail(err)
		}
		lock = &options.SingleInstanceLock{
			UniqueId: fmt.Sprintf("filebridge_%x", sha256.Sum256([]byte(profile))),
			OnSecondInstanceLaunch: func(data options.SecondInstanceData) {
				next, err := parseLaunch(data.Args, data.WorkingDirectory)
				if err == nil {
					app.activate(next.folder)
				}
			},
		}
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
		BackgroundColour:   app.background(),
		OnStartup:          app.startup,
		OnBeforeClose:      app.beforeClose,
		OnShutdown:         app.shutdown,
		SingleInstanceLock: lock,
		Bind:               []interface{}{app},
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
