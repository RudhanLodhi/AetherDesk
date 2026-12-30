# AetherDesk

A fast, lightweight, single-file Windows app that turns your PC and laptop into one shared workspace over local Wi-Fi — **no internet required**.

Control your desktop from your laptop (or vice versa), drag and drop files or entire folders, share a common clipboard for text and screenshots, and even route your laptop's microphone and webcam to your PC — all encrypted end-to-end with TLS 1.3.

![AetherDesk Demo](docs/demo.gif)

---

## Features

- **Single Clickable Executable (~9.3 MB)** — Zero installers, zero external DLLs. Drop `AetherDesk.exe` on both machines and double-click to run.
- **100% Offline Local Wi-Fi Discovery** — Automatic UDP LAN discovery with per-interface broadcasts, unicast replies, ARP-guided **Scan LAN**, and a **Discovery ON/OFF** switch when you want zero background LAN traffic.
- **Low-Latency Remote Desktop, Game Mode & Remote Audio** — GPU-accelerated **DXGI Desktop Duplication** (with automatic GDI fallback), 8-core parallel direct BGRA→YCbCr 4:2:0 encoding, adaptive dirty-tile updates, resolution scaling (`100%` / `75%` / `50%`), multi-monitor switching, **Remote System Audio** toggle (`Audio: ON/OFF` via native Windows WASAPI Loopback so you hear games, videos, and music from the remote PC), View-Only mode, 1-click screenshots, and **3D Game Pointer Lock (`FPS Mouse`)** for raw relative mouse input.
- **BitTorrent-Style Multi-GB Chunked File Transfer + Remote Explorer** — Drop multi-gigabyte files or entire folders directly onto the remote screen or Files tab. Splits files into **4 MiB pieces**, uploads **4 pieces in parallel** over TLS 1.3 with per-piece SHA-256 verification, shows a live qBittorrent-style piece availability map on both sender and receiver, supports **Pause / Resume / Cancel**, and resumes automatically from verified pieces on disk after a drop.
- **Unified Native Windows Clipboard** — Single shared clipboard across both PCs: press `Ctrl+C` on one machine and `Ctrl+V` directly on the other for text, code, links, or screenshots — even while minimized to the system tray.
- **Instant Host Take-Back Hotkey (`Ctrl+Alt+P`)** — Press **`Ctrl+Alt+P`** anywhere on the host PC (or click **Take Back Control** in the app / tray menu) to immediately revoke remote mouse & keyboard input and release any held keys; press again to resume.
- **Mic & Camera Input Bridge** — Stream your laptop's microphone (48 kHz PCM) and webcam to your PC over TLS 1.3. Route incoming mic audio directly to speakers or **VB-Cable** for Discord/Zoom/games, and feed the live remote camera into **OBS Virtual Camera** via the built-in localhost MJPEG endpoint.
- **Resilient Wi-Fi Drop Recovery** — Rides out brief Wi-Fi hiccups and automatically reconnects with a clean spinner overlay (including dynamic IP refresh and a 15-minute reconnect grace period).
- **Selective Sync & Local Security** — Toggle every capability independently (remote control, clipboard text, clipboard images, file transfers, mic, camera). All traffic uses **TLS 1.3** with ECDSA P-256 certificates, TOFU fingerprint pinning, rate-limited HMAC-SHA256 6-digit Pair PINs, interactive approval popups, and a 1-click **Disconnect All** kill switch (`Ctrl+Shift+D`).
- **4 Switchable Themes** — **Aether Midnight**, **Ashen Dark**, **Claude Warm Dark**, and **Claude Parchment Light**, plus a desktop menu bar and Command Palette (`Ctrl+K`).

---

## Latency & Performance

Because AetherDesk runs directly on your local Wi-Fi (1–5 ms network RTT) with GPU DXGI Desktop Duplication and an 8-core direct YCbCr encoder:

| Mode / Workload | Typical Latency (5 GHz LAN) | Notes |
| :--- | :--- | :--- |
| **Desktop / Coding / Browsing** | **~10–25 ms** | Dirty-tile updates (`0 KB/s` when static) |
| **Game Mode (`60 FPS • 75% Scale`)** | **~25–45 ms** | Smooth for RPGs, strategy, indie & casual 3D games + FPS Pointer Lock |
| **Ultra-Fast (`50% Scale`)** | **~20–35 ms** | Lowest capture & encode latency |
| **1080p Native Full-Motion (`100%`)** | **~35–60 ms** | Sharp text + video playback |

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
   - If Windows Firewall asks, allow **Private networks** (or click **Firewall Setup** in the app to configure UDP `47890` & TCP `47891`).
4. Both machines appear automatically under **Devices**. Click **Connect**, enter the **6-digit Pair PIN**, and click **Trust & Allow** on the approval prompt.
5. Future connections are 1-click instant and verified against the pinned TLS 1.3 certificate fingerprint.

### Using Laptop Mic & Camera in Discord / Zoom / OBS on Your PC
- **Microphone**: Install free [VB-Cable](https://vb-audio.com/Cable/) on your PC → in AetherDesk's **Mic & Camera** tab, set **Route Incoming Mic Audio To** → `CABLE Input` → select `CABLE Output` as your mic in Discord/Zoom/Windows.
- **Camera**: Click **Copy OBS / Virtual Cam URL** in AetherDesk's **Mic & Camera** tab → add it as a Media/Browser Source in OBS Studio → click **Start Virtual Camera**.

---

## Building from Source

Requires Windows 10/11 (x64) and Go 1.24+ (no CGO or C compiler needed):

```powershell
git clone https://github.com/RudhanLodhi/AetherDesk.git
cd AetherDesk

# Run tests
go test -v ./cmd/... ./internal/...

# Build standalone AetherDesk.exe
$env:CGO_ENABLED = "0"
go build -trimpath -ldflags="-s -w -H=windowsgui" -o AetherDesk.exe ./cmd/pc-share
```

---

## Contributing

Contributions are welcome! Check out [CONTRIBUTING.md](CONTRIBUTING.md) to get started.

## License

Released under the [MIT License](LICENSE).
