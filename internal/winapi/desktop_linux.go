//go:build linux

package winapi

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

type Tray struct {
	cb TrayCallbacks
}

func RunTray(tooltip string, cb TrayCallbacks) *Tray {
	if _, err := exec.LookPath("notify-send"); err == nil {
		_ = exec.Command("notify-send", "AetherDesk", "Running on local LAN ("+tooltip+")").Start()
	}
	return &Tray{cb: cb}
}

func (t *Tray) Remove() {}
func (t *Tray) Close()  {}

func SetHighResTimer()     {}
func RestoreHighResTimer() {}

// AcquireSingleInstance uses a POSIX flock file in /tmp so stale locks auto-clear on crash.
func AcquireSingleInstance(name string) (uintptr, bool) {
	safe := strings.NewReplacer("\\", "_", "/", "_", ":", "_").Replace(name)
	lockPath := filepath.Join(os.TempDir(), safe+".lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return 0, true
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return 0, false
	}
	return f.Fd(), true
}

func ReleaseSingleInstance(handle uintptr) {
	if handle != 0 {
		_ = syscall.Flock(int(handle), syscall.LOCK_UN)
		_ = syscall.Close(int(handle))
	}
}

func findLinuxAppBrowser() string {
	for _, bin := range []string{
		"google-chrome",
		"google-chrome-stable",
		"chromium",
		"chromium-browser",
		"brave-browser",
		"microsoft-edge",
		"microsoft-edge-stable",
	} {
		if p, err := exec.LookPath(bin); err == nil {
			return p
		}
	}
	return ""
}

func LaunchAppWindow(url string, dataDir string) {
	if bin := findLinuxAppBrowser(); bin != "" {
		args := []string{
			"--app=" + url,
			"--window-size=1340,840",
			"--no-first-run",
			"--no-default-browser-check",
		}
		if dataDir != "" {
			profileDir := filepath.Join(dataDir, "ui-profile")
			_ = os.MkdirAll(profileDir, 0700)
			args = append(args, "--user-data-dir="+profileDir)
		}
		if err := exec.Command(bin, args...).Start(); err == nil {
			return
		}
	}
	if _, err := exec.LookPath("xdg-open"); err == nil {
		_ = exec.Command("xdg-open", url).Start()
	}
}

func OpenFolder(path string) {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	if _, err := exec.LookPath("xdg-open"); err == nil {
		_ = exec.Command("xdg-open", abs).Start()
	}
}

func PickFolderDialog(title string) (string, error) {
	if title == "" {
		title = "Choose Folder — AetherDesk"
	}
	if _, err := exec.LookPath("zenity"); err == nil {
		out, err := exec.Command("zenity", "--file-selection", "--directory", "--title="+title).Output()
		if err != nil {
			return "", ErrDialogCancelled
		}
		p := strings.TrimSpace(string(out))
		if p == "" {
			return "", ErrDialogCancelled
		}
		return p, nil
	}
	if _, err := exec.LookPath("kdialog"); err == nil {
		out, err := exec.Command("kdialog", "--getexistingdirectory", ".", "--title", title).Output()
		if err != nil {
			return "", ErrDialogCancelled
		}
		p := strings.TrimSpace(string(out))
		if p == "" {
			return "", ErrDialogCancelled
		}
		return p, nil
	}
	return "", fmt.Errorf("install zenity or kdialog to use the graphical folder picker")
}

func ShowErrorDialog(title, message string) {
	fmt.Fprintf(os.Stderr, "[%s] %s\n", title, message)
	if _, err := exec.LookPath("zenity"); err == nil {
		_ = exec.Command("zenity", "--error", "--title="+title, "--text="+message).Run()
	}
}

func AddLANFirewallRules(discoveryPort, servicePort int) error {
	if _, err := exec.LookPath("ufw"); err == nil {
		script := fmt.Sprintf(
			"ufw allow %d/udp comment 'AetherDesk LAN Discovery' && ufw allow %d/tcp comment 'AetherDesk Encrypted Link' && ufw allow %d/udp comment 'AetherDesk Direct UDP Media'",
			discoveryPort, servicePort, servicePort,
		)
		if _, err := exec.LookPath("pkexec"); err == nil {
			return exec.Command("pkexec", "sh", "-c", script).Run()
		}
		return fmt.Errorf("run with sudo: %s", script)
	}
	if _, err := exec.LookPath("firewall-cmd"); err == nil {
		script := fmt.Sprintf(
			"firewall-cmd --permanent --add-port=%d/udp --add-port=%d/tcp --add-port=%d/udp && firewall-cmd --reload",
			discoveryPort, servicePort, servicePort,
		)
		if _, err := exec.LookPath("pkexec"); err == nil {
			return exec.Command("pkexec", "sh", "-c", script).Run()
		}
		return fmt.Errorf("run with sudo: %s", script)
	}
	return nil
}
