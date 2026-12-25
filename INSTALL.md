# Installing g0lite

g0lite ships as a single native binary. There is no installer framework, no Python environment, no WSL setup and no cgo.

## Install (no clone needed)

Release binaries, `install.sh`, `install.ps1` and `SHA256SUMS` are published on the [Releases page](https://github.com/k1lgor/g0lite/releases/latest).

### Windows (PowerShell)

```powershell
irm https://github.com/k1lgor/g0lite/releases/latest/download/install.ps1 | iex
```

The script detects x64/ARM64, downloads `g0lite-windows-<arch>.exe`, verifies its SHA-256 against `SHA256SUMS`, installs **`g0lite.exe` and `g0.exe`** to `%LOCALAPPDATA%\Programs\g0lite`, and adds that folder to your user `PATH`. Open a new terminal and run `g0lite`.

Optional environment variables before the one-liner:

```powershell
$env:G0LITE_VERSION = 'v0.1.0'                  # pin a release instead of latest
$env:G0LITE_INSTALL_DIR = 'D:\tools\g0lite'     # custom install folder
$env:G0LITE_NO_PATH = '1'                       # do not edit user PATH
$env:G0LITE_REPO = 'owner/repo'                 # fork or mirror
irm https://github.com/k1lgor/g0lite/releases/latest/download/install.ps1 | iex
```

### Linux / macOS

```sh
curl -fsSL https://github.com/k1lgor/g0lite/releases/latest/download/install.sh | sh
```

The script detects Linux/macOS and amd64/arm64, downloads the matching asset, verifies its SHA-256 against `SHA256SUMS`, installs **`g0lite` and `g0`** into `~/.local/bin`, and prints a `PATH` hint if needed.

Optional environment variables:

```sh
curl -fsSL https://github.com/k1lgor/g0lite/releases/latest/download/install.sh | \
  G0LITE_VERSION=v0.1.0 G0LITE_INSTALL_DIR="$HOME/bin" sh
```

Supported: `G0LITE_VERSION`, `G0LITE_INSTALL_DIR`, `G0LITE_REPO` (default `k1lgor/g0lite`).

### Go install

With Go 1.26 or newer:

```sh
go install github.com/k1lgor/g0lite/cmd/g0lite@latest
```

This builds and installs `g0lite` into your `GOBIN` folder. To get the short alias too, copy it beside itself:

```sh
cp "$(go env GOPATH)/bin/g0lite" "$(go env GOPATH)/bin/g0"
```

On Windows use `Copy-Item` to copy `g0lite.exe` to `g0.exe` in `go env GOPATH`'s `bin` folder.

### Manual download

Grab an asset from the [latest release](https://github.com/k1lgor/g0lite/releases/latest):

| Platform | Asset |
| --- | --- |
| Windows x64 | `g0lite-windows-amd64.exe` |
| Windows ARM64 | `g0lite-windows-arm64.exe` |
| Linux x64 | `g0lite-linux-amd64` |
| Linux ARM64 | `g0lite-linux-arm64` |
| macOS Intel | `g0lite-darwin-amd64` |
| macOS Apple Silicon | `g0lite-darwin-arm64` |

Rename or copy it to `g0lite` / `g0lite.exe` (and optionally `g0` / `g0.exe`) and put it on your `PATH`. Verify the download against `SHA256SUMS` if you like:

```sh
sha256sum -c SHA256SUMS --ignore-missing
```

## First run

```sh
g0lite            # start the interactive scrollback TUI
g0lite help       # list every command and option
g0lite info       # show version, session, config roots, plugins, skills
```

On first run g0lite creates its instance home at `~/.g0lite` (override with `--home <folder>` or `G0LITE_HOME`). Inside the session, `/help` lists commands, `/provider` and `/model` configure the model, and `/init` creates and trusts a project `.g0lite` folder.

## Build from source (development)

Requirements: **Go 1.26 or newer** (`go.mod` requires `go 1.26.0`).

From the repository checkout, build both names — the full `g0lite` and the short `g0` alias:

```sh
go build -trimpath -o g0lite ./cmd/g0lite
go build -trimpath -o g0 ./cmd/g0lite
```

On Windows (PowerShell or cmd):

```powershell
go build -trimpath -o g0lite.exe ./cmd/g0lite
go build -trimpath -o g0.exe ./cmd/g0lite
```

Tip: the second command is the same binary under another name. `copy g0lite g0` / `copy g0lite.exe g0.exe` works too and skips the extra compile. For smaller release-style binaries add `-ldflags="-s -w"` (see [BENCHMARKS.md](BENCHMARKS.md)).

### Cross-compile

```sh
# Windows (from Linux/macOS) — build g0lite.exe, then copy to g0.exe
GOOS=windows GOARCH=amd64 go build -trimpath -o g0lite.exe ./cmd/g0lite
cp g0lite.exe g0.exe

# Linux — build g0lite, then copy to g0
GOOS=linux GOARCH=amd64 go build -trimpath -o g0lite ./cmd/g0lite
cp g0lite g0

# macOS (Apple Silicon)
GOOS=darwin GOARCH=arm64 go build -trimpath -o g0lite ./cmd/g0lite
cp g0lite g0
```

PowerShell equivalent:

```powershell
$env:GOOS = "windows"; $env:GOARCH = "amd64"
go build -trimpath -o g0lite.exe ./cmd/g0lite
Copy-Item g0lite.exe g0.exe
```

The release workflow builds all six targets (`windows`/`linux`/`darwin` × `amd64`/`arm64`) with `CGO_ENABLED=0`, `-trimpath` and `-ldflags="-s -w"`. Pushing a tag `v*` that matches `internal/version.Version` publishes the release assets, installers and `SHA256SUMS`.

### Developer install

Copy both built binaries (`g0lite` and `g0`) anywhere on your `PATH`:

- **Linux/macOS:** `~/.local/bin/g0lite` and `~/.local/bin/g0` (or `/usr/local/bin/`).
- **Windows:** `%LOCALAPPDATA%\Programs\g0lite\g0lite.exe` and `g0.exe`, then add that folder to `PATH`.

## Tests

```sh
go test ./...
```

Terminal integration tests use a real shell (PowerShell/ConPTY on Windows, bash PTY on Unix):

```sh
go test -tags integration ./internal/terminal
```

On Linux (WSL example):

```sh
GOCACHE=/tmp/gocache GOPATH=/tmp/gopath go test ./... -count=1
```

CI runs formatting, `go vet`, unit tests and terminal integration tests on Linux and Windows (`.github/workflows/ci.yml`).

## Updating

Re-run the install one-liner (or download the latest release binary and replace the old one). g0lite is a standalone binary with no built-in installer feed; the bundled `update` plugin tracks its notice/mode only.
