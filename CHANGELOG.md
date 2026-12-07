# Changelog

## Unreleased

- Nemo: right-click an empty spot inside a folder and choose **Open this folder
  in FileBridge** to show the current folder in the left panel.
- `make install-user` installs FileBridge, its menu entry and the Nemo actions
  into `~/.local`.

## 1.0.0

First release.

- Two-panel file manager for this computer (the whole disk), SFTP, FTP and FTPS.
- Small files move as tar streams when the server has a shell with GNU tar or
  bsdtar; big files move as parallel ranges over several SSH channels.
- One SSH connection per server shared by panels, listings and transfers.
- Background transfer queue with conflict rules, cancel and retry.
- Packages: .deb (amd64, arm64), Linux tarball, Windows zip, macOS universal app.
