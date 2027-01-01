# AetherDesk

A fast, lightweight, single-file Windows app that turns your PC and laptop into one shared workspace over local Wi-Fi — **no internet required**.

Control your desktop from your laptop (or vice versa), drag and drop files or entire folders, share a common clipboard for text and screenshots, and even route your laptop's microphone and webcam to your PC — all encrypted end-to-end with TLS 1.3.

![AetherDesk Demo](docs/demo.gif)

---

## Features

- **Single Clickable Executable (~9.4 MB Windows / ~8.9 MB Static Linux ELF)** — Zero installers, zero external DLLs or `.so` dependencies (`CGO_ENABLED=0`, 100% statically linked on Linux). Drop the binary anywhere and run; app data is stored cleanly in `%LOCALAPPDATA%\AetherDesk` (Windows) or `~/.local/share/aetherdesk` (Linux) and received files default to `Documents/AetherDesk`.
- **100% Offline Local Wi-Fi Discovery** — Automatic UDP LAN discovery with per-interface broadcasts, unicast replies, ARP-guided **Scan LAN** (`/proc/net/arp` on Linux), and a **Discovery ON/OFF** switch when you want zero background LAN traffic.
- **On-Demand Low-Latency Streaming (H.264 + Direct UDP Media Plane)** — Connecting starts with **`0 KB/s` video** until you click **Start Stream**, keeping Wi-Fi latency minimal when you only need files, clipboard, or mic/cam. Streaming pairs GPU-accelerated **DXGI Desktop Duplication** + **Media Foundation H.264** (Windows) or **NVENC / VA-API / `libx264`** (Linux) with browser **WebCodecs `VideoDecoder`** for **10–25× less Wi-Fi bandwidth** (~2–6 Mbps at 60 FPS) over a dedicated **Direct UDP Media Plane** (lightweight 2-way handshake, instant PLI recovery, adaptive bitrate control, automatic TLS fallback) + **4:1 IMA-ADPCM** system audio.
- **True FPS Mode (`Esc + ~` Exit), Hardware Scancodes & System Key Capture** — Hardware scan code input (`KEYEVENTF_SCANCODE`) ensures WASD and game controls work natively inside fullscreen DirectInput / Raw Input games. **FPS Mode** locks fullscreen, raw unaccelerated mouse, and full keyboard sync (`Esc` forwards to the game; press **`Esc + ~`** together to exit). **Keys Lock** captures `Win` and `Alt+Tab` shortcuts directly to the remote PC.
- **Granular File Access Control + Multi-GB Chunked Transfers** — Choose exactly what a connected peer can see: **Drop & Accept Only** *(default — zero drives exposed, prompts you to Accept/Decline every incoming file)*, **Specific Shared Folders** *(strict server-side folder jail)*, or **Full Drives**. Supports standalone **Files**-only connections, **4 MiB** parallel SHA-256 verified chunks with live piece-map, Pause/Resume/Cancel, and native **Save Folder…** picker.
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

## Linux Multi-Distro Compatibility & Known Limitations

`AetherDesk-linux-amd64` and `AetherDesk-linux-arm64` are **100% statically linked ELF binaries** (`CGO_ENABLED=0`, zero glibc/musl or `.so` library dependencies), so the single executable launches natively across virtually any Linux distribution.

| Linux Environment / Distro | Binary Runs | As Viewer (Controlling Windows/Linux) | As Host (Screen + Input + Audio) | Notes |
| :--- | :---: | :---: | :---: | :--- |
| **Ubuntu / Debian / Linux Mint / Pop!_OS (X11)** | ✅ | ✅ Full 60 FPS + Audio + Files | ✅ Full (`./install-linux-deps.sh`) | Best Linux host experience today |
| **Fedora / Arch / EndeavourOS / SteamOS (X11)** | ✅ | ✅ Full 60 FPS + Audio + Files | ✅ Full (`ffmpeg`, `xdotool`, `xclip`) | Hardware H.264 auto-detects NVENC / VA-API |
| **Ubuntu 24.04+ / Fedora 40+ / KDE 6 (GNOME/KDE Wayland)** | ✅ | ✅ Full 60 FPS + Audio + Files | ⚠️ Partial (Files, Clipboard, Audio work; Screen/Input limited) | GNOME/KDE Wayland restrict `x11grab` & `xdotool`; switch session to X11 for hosting until XDG ScreenCast Portal is added |
| **Sway / Hyprland (`wlroots` Wayland)** | ✅ | ✅ Full 60 FPS + Audio + Files | ⚠️ Partial (`grim` capture + `wl-clipboard` + `ydotool` mouse) | Full keyboard injection on Wayland requires `ydotoold` |
| **Alpine (musl) / NixOS / Raspberry Pi OS (ARM64) / WSL2** | ✅ | ✅ Full (Files, Clipboard, LAN) | ⚠️ Headless / X11-dependent | Static ELF runs with zero libc conflicts; install optional CLI tools via your distro's package manager |

**Known Linux Host Limitations (v2.1.0):**
- **Wayland Screen Capture (GNOME/KDE):** Native XDG Desktop Portal ScreenCast + PipeWire video capture is not yet implemented — use an X11 session when hosting a Linux desktop, or use Linux freely as a viewer/file-transfer node on Wayland.
- **Global `Ctrl+Alt+P` Hotkey & Tray Icon:** Linux runs tray-free with desktop notifications (`notify-send`); use the in-app **Take Back Control** button on the Devices tab.

---

## Contributing

Contributions are welcome! Check out [CONTRIBUTING.md](CONTRIBUTING.md) to get started.

## License

Released under the [MIT License](LICENSE).
