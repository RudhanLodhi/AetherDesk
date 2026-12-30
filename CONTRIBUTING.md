# Contributing to AetherDesk

Thanks for checking out AetherDesk! Contributions, bug reports, and ideas are always welcome.

## Getting Started

1. **Fork & clone** the repository:
   ```powershell
   git clone https://github.com/RudhanLodhi/AetherDesk.git
   cd AetherDesk
   ```
2. **Prerequisites**:
   - Windows 10 or Windows 11 (x64)
   - Go 1.24+ (no CGO / C compiler required — everything compiles with `CGO_ENABLED=0`)
3. **Run tests**:
   ```powershell
   go test -v ./cmd/... ./internal/...
   ```
4. **Build the standalone executable**:
   ```powershell
   go build -trimpath -ldflags="-s -w -H=windowsgui" -o AetherDesk.exe ./cmd/pc-share
   ```
   *(Or run `.\build.ps1` if using a local toolchain inside `tools/go`.)*

## Project Layout

```
cmd/
  pc-share/       # Entrypoint, single-instance mutex, tray & server wiring
  genicon/        # Procedural multi-resolution Windows .ico generator
internal/
  config/         # Persistent config, ECDSA P-256 cert/key, PIN, trusted devices
  discovery/      # Offline LAN UDP broadcast + unicast reply + TCP /24 subnet probe
  protocol/       # TLS 1.3 peer server/client, HMAC auth, streaming file & media bridge
  winapi/         # DXGI Desktop Duplication, GDI fallback, SendInput, clipboard, tray
  ui/             # Localhost bridge server + embedded HTML/CSS/JS desktop UI
```

## Pull Request Guidelines

- Keep PRs focused on a single fix or feature.
- Run `go test ./cmd/... ./internal/...` and `node --check internal/ui/static/app.js` before opening a PR.
- Keep the binary self-contained (avoid adding external runtime DLL dependencies).
- Be respectful and keep discussions constructive.

## Reporting Bugs

When opening an issue, include:
- Windows version (e.g., Windows 11 24H2)
- Whether both devices are on the same local Wi-Fi/subnet and Private network profile
- Steps to reproduce and any relevant behavior
