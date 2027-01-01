#!/usr/bin/env bash
set -euo pipefail

echo "Installing optional runtime tools for AetherDesk Linux (60 FPS H.264, input, clipboard, audio, folder picker)..."

if command -v apt-get >/dev/null 2>&1; then
  sudo apt-get update
  sudo apt-get install -y ffmpeg xdotool xclip wl-clipboard zenity pulseaudio-utils
elif command -v dnf >/dev/null 2>&1; then
  sudo dnf install -y ffmpeg xdotool xclip wl-clipboard zenity pulseaudio-utils
elif command -v pacman >/dev/null 2>&1; then
  sudo pacman -Sy --noconfirm ffmpeg xdotool xclip wl-clipboard zenity libpulse
else
  echo "Unsupported package manager. Please install: ffmpeg, xdotool (or ydotool), xclip (or wl-clipboard), zenity, and parec/pw-record."
  exit 1
fi

echo "Done! Make AetherDesk-linux-amd64 executable and run it:"
echo "  chmod +x ./AetherDesk-linux-amd64 && ./AetherDesk-linux-amd64"
