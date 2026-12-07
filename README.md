# FileBridge

A fast two-panel file manager for your computer and your servers.
Copy and move files between this computer and any number of **SFTP**, **FTP** and
**FTPS** servers - or straight from one server to another - in one window.

[ภาษาไทย](README.th.md) · [Website](https://goragodwiriya.github.io/filebridge/) · [Download](https://github.com/goragodwiriya/filebridge/releases/latest)

![FileBridge: this computer on the left, an SFTP server on the right](docs/images/main-light.png)

## Why it is fast

| | Before (file by file) | FileBridge | |
|---|---:|---:|---:|
| Upload 2,000 small files | 47.4 s | **1.6 s** | 30× |
| Download 2,000 small files | 48.7 s | **1.4 s** | 35× |
| Download one 256 MB file | 8.9 s | **3.0 s** | 3× |
| Upload one 256 MB file | 8.7 s | **3.0 s** | 3× |

*Measured with the test suite's SSH server over a simulated 30 ms link, four
transfers at once (`FB_BENCH=1 go test ./internal/transfer -run SpeedComparison -v`).*

- **Small files travel as tar streams.** Over SSH every file normally costs an
  open, a write and a close - three round trips. When the server has a shell
  with GNU tar or bsdtar, FileBridge packs hundreds of small files into one
  stream, renames them on the way so conflict rules still apply, and unpacks
  them on the other side. Servers without a shell simply get the normal path.
- **Big files move in parallel ranges.** One SSH channel carries at most one
  window of data per round trip, so a large file is split into 32 MB ranges sent
  over several channels at once.
- **Connections stay open.** One SSH connection per server serves every panel,
  listing and transfer as separate channels: opening the next folder costs one
  round trip, not a new handshake.
- **Listing and copying overlap.** The first file starts moving while the rest of
  the tree is still being listed, eight folders at a time.
- **Same server, no detour.** A copy or move inside one SSH server runs as
  `cp -a` / `mv` on the server itself.

## Features

- Two independent panels, each on its own connection: this computer (the whole
  disk; all drives on Windows), SFTP, FTP or FTPS.
- Copy or move with the arrow buttons, drag and drop, or <kbd>F5</kbd> / <kbd>F6</kbd>;
  drop files from your system file manager onto a panel to upload them.
- In Nemo, right-click a folder and choose **Open in FileBridge**, or right-click
  an empty spot inside a folder and choose **Open this folder in FileBridge**, to
  show it in the left panel - ready to upload from. FileBridge launches if
  needed, or the open window switches to that folder. The Linux `.deb` installs
  both menu actions; `make install-user` installs them into `~/.local`. With the
  tarball, put `filebridge` on your PATH and copy `filebridge.nemo_action` and
  `filebridge-here.nemo_action` to `~/.local/share/nemo/actions/`.
- Background transfer queue with progress, speed, time left, cancel and retry.
- Conflict policy per transfer: overwrite, only if newer, keep both, or skip.
- Create, rename, delete and chmod; edit text files in place; view images with
  zoom and ← / → through the folder.
- SFTP with password, private key (with passphrase) or ssh-agent; host keys
  pinned on first use. FTP passive and active, FTPS with explicit TLS.
- Files in flight per server, so a server that allows two sessions and one that
  allows ten can share a transfer.
- Keyboard-driven, dark and light themes, English and Thai.

![Transfer queue while a folder uploads](docs/images/queue-running.png)

## Install

Download the file for your system from the
[latest release](https://github.com/goragodwiriya/filebridge/releases/latest).

| System | File | |
|---|---|---|
| Debian 12, Ubuntu 22.04+, Mint 21+ | `filebridge_<version>_amd64.deb` / `_arm64.deb` | `sudo apt install ./filebridge_*.deb` |
| Other Linux | `filebridge_<version>_linux_<arch>.tar.gz` | needs GTK 3 and WebKitGTK 4.1 |
| Windows 10 / 11 | `filebridge_<version>_windows_amd64.zip` | uses the WebView2 runtime that ships with Windows |
| macOS 10.15+ | `FileBridge_<version>_macos_universal.zip` | Apple silicon and Intel |

The Windows and macOS builds are not signed with a paid certificate. On macOS,
right-click FileBridge.app and choose **Open** the first time. On Windows, choose
**More info → Run anyway** if SmartScreen asks.

## Keyboard

| Key | Action | Key | Action |
|---|---|---|---|
| <kbd>Tab</kbd> | Switch panel | <kbd>F5</kbd> | Copy to the other panel |
| <kbd>Enter</kbd> | Open folder / file | <kbd>F6</kbd> | Move to the other panel |
| <kbd>Backspace</kbd> | Up one level | <kbd>F7</kbd> | New folder |
| <kbd>Space</kbd> | Select the row under the cursor | <kbd>F8</kbd> / <kbd>Delete</kbd> | Delete |
| <kbd>↑</kbd> <kbd>↓</kbd> | Move the cursor | <kbd>F2</kbd> | Rename |
| <kbd>F3</kbd> | View | <kbd>F4</kbd> | Edit as text |
| <kbd>Ctrl</kbd>+<kbd>A</kbd> | Select all | <kbd>Ctrl</kbd>+<kbd>R</kbd> | Reload |
| <kbd>Ctrl</kbd>+<kbd>F</kbd> | Filter | <kbd>Ctrl</kbd>+<kbd>D</kbd> | Download to a folder |
| <kbd>Ctrl</kbd>+<kbd>H</kbd> | Show hidden files | <kbd>?</kbd> | All shortcuts |

## Settings and data

Everything lives in one folder, opened from the user menu → **Settings folder**:

| System | Folder |
|---|---|
| Linux | `~/.config/filebridge/` |
| macOS | `~/Library/Application Support/filebridge/` |
| Windows | `%AppData%\filebridge\` |

| File | Holds |
|---|---|
| `settings.json` | Files in flight per transfer (`transferWorkers`, default 4), timeouts, SSH keepalive, largest file the editor opens, language, theme |
| `sites.json` | Saved connections. Passwords, keys and passphrases are encrypted (XSalsa20-Poly1305) |
| `secret.key` | The key for those secrets - keep it private, back it up with `sites.json` |
| `known_hosts.json` | Pinned SSH host keys |
| `jobs.json` | Transfer history |

Start with another folder with `filebridge -config <folder>`; `filebridge -version`
prints the version.

## Build from source

You need Go 1.21 or newer (it downloads the toolchain `go.mod` asks for).

**Linux** (Debian/Ubuntu package names):

```bash
sudo apt install golang-go build-essential pkg-config libgtk-3-dev libwebkit2gtk-4.1-dev
make            # build/bin/filebridge
make deb        # build/filebridge_<version>_<arch>.deb
make test       # go vet + tests
make windows    # build/bin/filebridge.exe - cross-compiled, no C compiler needed
```

**macOS** (Xcode command line tools): `make macos` builds `build/FileBridge.app`
as a universal binary and zips it.

The FTP tests need a real server: install `pyftpdlib` and see the top of
`internal/transfer/ftp_test.go`. Without it they are skipped.

### Project layout

```
main.go, app.go      Wails window and the one Call(action, payload) the page uses
assets.go            serves the page shell, static files and image previews
frontend/            HTML, CSS and JavaScript (no build step) and lang/*.json
internal/fsx/        drivers: local disk, SFTP, FTP/FTPS; tar streams and ranged I/O
internal/session/    one live connection per server, shared by panels and transfers
internal/transfer/   queue, scanner, workers, tar batches, ranged big files
internal/config/     settings, saved connections, encryption, host keys
packaging/, scripts/ .deb and .app packaging, test FTP server
docs/                the project website (GitHub Pages)
```

### Releasing

Set the new version in `VERSION`, commit, then push a matching tag:

```bash
git tag v1.0.0 && git push origin v1.0.0
```

`.github/workflows/release.yml` builds the .deb packages (amd64, arm64), Linux
tarballs, the Windows zip and the macOS app, and publishes them as a GitHub
release with checksums.

## License

[MIT](LICENSE)
