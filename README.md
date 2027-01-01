# AetherDesk

A fast, lightweight, single-file Windows app that turns your PC and laptop into one shared workspace over local Wi-Fi — **no internet required**.

Control your desktop from your laptop (or vice versa), drag and drop files or entire folders, share a common clipboard for text and screenshots, and even route your laptop's microphone and webcam to your PC — all encrypted end-to-end with TLS 1.3.

![AetherDesk Demo](docs/demo.gif)

---

## Features

- **Single Clickable Executable (~9.4 MB)** — Zero installers, zero external DLLs. Drop `AetherDesk.exe` anywhere and double-click to run; app data is stored cleanly in `%LOCALAPPDATA%\AetherDesk` (never cluttering your Desktop or exe folder) and received files default to `Documents\AetherDesk`.
- **100% Offline Local Wi-Fi Discovery** — Automatic UDP LAN discovery with per-interface broadcasts, unicast replies, ARP-guided **Scan LAN**, and a **Discovery ON/OFF** switch when you want zero background LAN traffic.
- **Low-Latency Remote Desktop, Hardware H.264 & Direct UDP Media Plane** — GPU-accelerated **DXGI Desktop Duplication** (with automatic GDI fallback) paired with **Windows Media Foundation H.264** (`Constrained Baseline`, zero B-frames, compact VBV pacing) and browser **WebCodecs `VideoDecoder`** for **10–25× less Wi-Fi bandwidth** (~2–6 Mbps at 60 FPS) than MJPEG. High-frequency video and **4:1 IMA-ADPCM compressed system audio** stream over a dedicated **Direct UDP Media Plane** (lightweight 2-way handshake, MTU-safe 1,340 B datagrams, instant UDP PLI keyframe recovery, adaptive bitrate control — zero TCP head-of-line blocking, with automatic TLS WebSocket fallback) backed by 1 ms Windows high-resolution timers.
- **True FPS Mode (`Esc + ~` Exit), Hardware Scancodes & System Key Capture** — Hardware scan code input (`KEYEVENTF_SCANCODE`) ensures WASD and game controls work natively inside fullscreen DirectInput / Raw Input games. **FPS Mode** locks fullscreen, raw unaccelerated mouse, and full keyboard sync (`Esc` forwards to the game; press **`Esc + ~`** together to exit). **Keys Lock** captures `Win` and `Alt+Tab` shortcuts directly to the remote PC.
- **Standalone File-Only Mode & BitTorrent-Style Multi-GB Chunked Transfers** — Click **Files** on any discovered peer (or Direct IP) to transfer files/folders *without* starting a remote desktop stream. Splits multi-gigabyte files into **4 MiB pieces**, uploads **4 pieces in parallel** over TLS 1.3 with per-piece SHA-256 verification, shows a live qBittorrent-style piece availability map on both sender and receiver, supports **Pause / Resume / Cancel**, resumes automatically from verified pieces on disk, and lets the receiver pick any destination folder via the native Windows **Save Folder…** picker.
- **Unified Native Windows Clipboard** — Single shared clipboard across both PCs: press `Ctrl+C` on one machine and `Ctrl+V` directly on the other for text, code, links, or screenshots — even while minimized to the system tray.
- **Instant Host Take-Back Hotkey (`Ctrl+Alt+P`)** — Press **`Ctrl+Alt+P`** anywhere on the host PC (or click **Take Back Control** in the app / tray menu) to immediately revoke remote mouse & keyboard input and release any held keys; press again to resume.
- **Mic & Camera Input Bridge** — Stream your laptop's microphone (48 kHz PCM) and webcam to your PC over TLS 1.3. Route incoming mic audio directly to speakers or **VB-Cable** for Discord/Zoom/games, and feed the live remote camera into **OBS Virtual Camera** via the built-in localhost MJPEG endpoint.
- **Resilient Wi-Fi Drop Recovery** — Rides out brief Wi-Fi hiccups and automatically reconnects with a clean spinner overlay (including dynamic IP refresh and a 15-minute reconnect grace period).
- **Selective Sync & Local Security** — Toggle every capability independently (remote control, clipboard text, clipboard images, file transfers, mic, camera). All traffic uses **TLS 1.3** with ECDSA P-256 certificates, TOFU fingerprint pinning, rate-limited HMAC-SHA256 6-digit Pair PINs, interactive approval popups, and a 1-click **Disconnect All** kill switch (`Ctrl+Shift+D`).
- **4 Switchable Themes** — **Aether Midnight**, **Ashen Dark**, **Claude Warm Dark**, and **Claude Parchment Light**, plus a desktop menu bar and Command Palette (`Ctrl+K`).

---

## Latency & Performance

AetherDesk splits its **Control Plane** (TLS 1.3 TCP for auth, keyboard/mouse input, clipboard, and files) from its **Direct UDP Media Plane** (MTU-safe raw UDP datagrams with zero TCP retransmit stalls), using Windows Media Foundation H.264 + WebCodecs GPU decoding and 4:1 IMA-ADPCM audio:

| Mode / Workload | Typical Bandwidth (60 FPS) | Typical Latency (LAN/Wi-Fi) | Notes |
| :--- | :--- | :--- | :--- |
| **Desktop / Coding / Browsing** | **0–2 Mbps** | **~8–18 ms** | Static desktop sends `0 KB/s`; sharp 100% scaling |
| **Game Mode (`60 FPS • 75% • 6 Mbps`)** | **2–6 Mbps** | **~15–30 ms** | True 60 FPS even on 2.4 GHz Wi-Fi + FPS Pointer Lock |
| **Low Bandwidth Wi-Fi (`60 FPS • 50% • 1.5 Mbps`)** | **0.8–1.5 Mbps** | **~12–25 ms** | Adaptive bitrate prevents Wi-Fi bufferbloat & ping spikes |
| **Remote System Audio (48 kHz Stereo)** | **384 kbps** | **~20 ms** | Stateless 4:1 IMA-ADPCM (1 UDP packet per 12 ms) |

---

## Screenshots

| Aether Midnight (Devices) | Claude Warm Dark (Sync & Themes) |
| :---: | :---: |
| ![Aether Midnight](docs/screenshots/devices-midnight.png) | ![Claude Warm Dark](docs/screenshots/themes-claude-dark.png) |

| Ashen Dark (Mic & Camera Bridge) | Claude Parchment Light |
| :---: | :---: |
| ![Ashen Dark](docs/screenshots/media-ashen.png) | ![Claude Parchment](docs/screenshots/devices-claude-light.png) |

---

## Quick Start

1. Download **`AetherDesk.exe`** from the [Releases](https://github.com/RudhanLodhi/AetherDesk/releases) page (or build it from source below).
2. Copy `AetherDesk.exe` onto both your **PC** and your **laptop** (connected to the same local Wi-Fi / LAN).
3. Double-click `AetherDesk.exe` on both machines.
   - If Windows Firewall asks, allow **Private networks** (or click **Firewall Setup** in the app to configure UDP `47890`, TCP `47891`, and UDP `47891`).
4. Both machines appear automatically under **Devices**. Click **Connect** for full Remote Desktop, or **Files** for standalone file transfers without streaming video. Enter the **6-digit Pair PIN**, and click **Trust & Allow** on the approval prompt.
5. Future connections are 1-click instant and verified against the pinned TLS 1.3 certificate fingerprint.

### Using Laptop Mic & Camera in Discord / Zoom / OBS on Your PC
- **Microphone**: Install free [VB-Cable](https://vb-audio.com/Cable/) on your PC → in AetherDesk's **Mic & Camera** tab, set **Route Incoming Mic Audio To** → `CABLE Input` → select `CABLE Output` as your mic in Discord/Zoom/Windows.
- **Camera**: Click **Copy OBS / Virtual Cam URL** in AetherDesk's **Mic & Camera** tab → add it as a Media/Browser Source in OBS Studio → click **Start Virtual Camera**.

---

## Building from Source

Requires Go 1.24+ (no CGO or C compiler needed):

### Windows (x64)
```powershell
git clone https://github.com/RudhanLodhi/AetherDesk.git
cd AetherDesk

# Run tests
go test -v ./cmd/... ./internal/...

# Build standalone AetherDesk.exe
$env:CGO_ENABLED = "0"
go build -trimpath -ldflags="-s -w -H=windowsgui" -o AetherDesk.exe ./cmd/pc-share
```

### Linux (x64 & ARM64 — Ubuntu, Fedora, Arch, SteamOS)
```bash
# Install optional runtime tools (60 FPS H.264 capture, input, clipboard, audio, folder picker)
chmod +x ./install-linux-deps.sh && ./install-linux-deps.sh

# Build standalone Linux binary (or cross-compile from Windows with .\build-linux.ps1)
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o AetherDesk-linux-amd64 ./cmd/pc-share
chmod +x ./AetherDesk-linux-amd64 && ./AetherDesk-linux-amd64
```

> **Cross-OS Ready:** Linux and Windows machines share the exact same TLS 1.3 + Direct UDP Media Plane protocol (`Linux ↔ Windows` and `Linux ↔ Linux` work out of the box), and the platform layer is cleanly split with Go build tags so `macOS` (`*_darwin.go`) can drop in cleanly next.

---

## Contributing

Contributions are welcome! Check out [CONTRIBUTING.md](CONTRIBUTING.md) to get started.

## License

Released under the [MIT License](LICENSE).
