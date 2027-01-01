//go:build linux

package winapi

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const maxClipboardImageBytes = 6 * 1024 * 1024

type ClipboardMonitor struct {
	mu              sync.Mutex
	lastAppliedHash string
	stopCh          chan struct{}
	onChange        func(item ClipboardItem)
}

func NewClipboardMonitor(onChange func(item ClipboardItem)) *ClipboardMonitor {
	var initHash string
	if item, ok := ReadClipboard(); ok {
		initHash = item.Hash
	}
	return &ClipboardMonitor{
		lastAppliedHash: initHash,
		stopCh:          make(chan struct{}),
		onChange:        onChange,
	}
}

func (m *ClipboardMonitor) Start() {
	go func() {
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-m.stopCh:
				return
			case <-ticker.C:
				item, ok := ReadClipboard()
				if !ok || item.Hash == "" {
					continue
				}
				m.mu.Lock()
				isEcho := item.Hash == m.lastAppliedHash
				if !isEcho {
					m.lastAppliedHash = item.Hash
				}
				m.mu.Unlock()
				if !isEcho && m.onChange != nil {
					m.onChange(item)
				}
			}
		}
	}()
}

func (m *ClipboardMonitor) Stop() {
	select {
	case <-m.stopCh:
	default:
		close(m.stopCh)
	}
}

func (m *ClipboardMonitor) ApplyRemote(item ClipboardItem) error {
	if item.Hash == "" {
		if item.Kind == "text" {
			item.Hash = ComputeClipboardHash("text", []byte(item.Text))
		} else {
			item.Hash = ComputeClipboardHash("image", item.PNG)
		}
	}
	m.mu.Lock()
	m.lastAppliedHash = item.Hash
	m.mu.Unlock()

	if item.Kind == "text" {
		return WriteClipboardText(item.Text)
	}
	if item.Kind == "image" && len(item.PNG) > 0 {
		return WriteClipboardPNG(item.PNG)
	}
	return nil
}

func isWayland() bool {
	return os.Getenv("WAYLAND_DISPLAY") != ""
}

func ReadClipboard() (ClipboardItem, bool) {
	// Wayland: wl-paste
	if isWayland() {
		if _, err := exec.LookPath("wl-paste"); err == nil {
			if out, err := exec.Command("wl-paste", "--no-newline", "--type", "text/plain").Output(); err == nil && len(out) > 0 {
				text := string(out)
				return ClipboardItem{Kind: "text", Text: text, Hash: ComputeClipboardHash("text", out)}, true
			}
			if out, err := exec.Command("wl-paste", "--type", "image/png").Output(); err == nil && len(out) > 8 && len(out) <= maxClipboardImageBytes {
				return ClipboardItem{Kind: "image", PNG: out, Hash: ComputeClipboardHash("image", out)}, true
			}
		}
	}

	// X11: xclip
	if _, err := exec.LookPath("xclip"); err == nil {
		if targets, err := exec.Command("xclip", "-selection", "clipboard", "-t", "TARGETS", "-o").Output(); err == nil {
			tStr := string(targets)
			if strings.Contains(tStr, "UTF8_STRING") || strings.Contains(tStr, "text/plain") {
				if out, err := exec.Command("xclip", "-selection", "clipboard", "-o").Output(); err == nil && len(out) > 0 {
					return ClipboardItem{Kind: "text", Text: string(out), Hash: ComputeClipboardHash("text", out)}, true
				}
			}
			if strings.Contains(tStr, "image/png") {
				if out, err := exec.Command("xclip", "-selection", "clipboard", "-t", "image/png", "-o").Output(); err == nil && len(out) > 8 && len(out) <= maxClipboardImageBytes {
					return ClipboardItem{Kind: "image", PNG: out, Hash: ComputeClipboardHash("image", out)}, true
				}
			}
		}
	}

	// Fallback X11: xsel
	if _, err := exec.LookPath("xsel"); err == nil {
		if out, err := exec.Command("xsel", "--clipboard", "--output").Output(); err == nil && len(out) > 0 {
			return ClipboardItem{Kind: "text", Text: string(out), Hash: ComputeClipboardHash("text", out)}, true
		}
	}
	return ClipboardItem{}, false
}

func WriteClipboardText(text string) error {
	if isWayland() {
		if _, err := exec.LookPath("wl-copy"); err == nil {
			cmd := exec.Command("wl-copy")
			cmd.Stdin = strings.NewReader(text)
			return cmd.Run()
		}
	}
	if _, err := exec.LookPath("xclip"); err == nil {
		cmd := exec.Command("xclip", "-selection", "clipboard", "-in")
		cmd.Stdin = strings.NewReader(text)
		return cmd.Run()
	}
	if _, err := exec.LookPath("xsel"); err == nil {
		cmd := exec.Command("xsel", "--clipboard", "--input")
		cmd.Stdin = strings.NewReader(text)
		return cmd.Run()
	}
	return fmt.Errorf("no clipboard tool found (install xclip or wl-clipboard)")
}

func WriteClipboardPNG(pngBytes []byte) error {
	if isWayland() {
		if _, err := exec.LookPath("wl-copy"); err == nil {
			cmd := exec.Command("wl-copy", "--type", "image/png")
			cmd.Stdin = bytes.NewReader(pngBytes)
			return cmd.Run()
		}
	}
	if _, err := exec.LookPath("xclip"); err == nil {
		cmd := exec.Command("xclip", "-selection", "clipboard", "-t", "image/png", "-in")
		cmd.Stdin = bytes.NewReader(pngBytes)
		return cmd.Run()
	}
	return fmt.Errorf("no image clipboard tool found (install xclip or wl-clipboard)")
}
