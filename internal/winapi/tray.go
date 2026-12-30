package winapi

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

var (
	shell32 = syscall.NewLazyDLL("shell32.dll")

	procShellNotifyIconW    = shell32.NewProc("Shell_NotifyIconW")
	procShellExecuteW       = shell32.NewProc("ShellExecuteW")
	procRegisterClassExW    = user32.NewProc("RegisterClassExW")
	procCreateWindowExW     = user32.NewProc("CreateWindowExW")
	procDefWindowProcW      = user32.NewProc("DefWindowProcW")
	procGetMessageW         = user32.NewProc("GetMessageW")
	procTranslateMessage    = user32.NewProc("TranslateMessage")
	procDispatchMessageW    = user32.NewProc("DispatchMessageW")
	procPostQuitMessage     = user32.NewProc("PostQuitMessage")
	procPostMessageW        = user32.NewProc("PostMessageW")
	procCreatePopupMenu     = user32.NewProc("CreatePopupMenu")
	procAppendMenuW         = user32.NewProc("AppendMenuW")
	procTrackPopupMenu      = user32.NewProc("TrackPopupMenu")
	procDestroyMenu         = user32.NewProc("DestroyMenu")
	procSetForegroundWindow = user32.NewProc("SetForegroundWindow")
	procGetCursorPos        = user32.NewProc("GetCursorPos")
	procLoadIconW           = user32.NewProc("LoadIconW")
	procMessageBoxW         = user32.NewProc("MessageBoxW")
	procRegisterHotKey      = user32.NewProc("RegisterHotKey")
	procUnregisterHotKey    = user32.NewProc("UnregisterHotKey")
	procCreateIconFromResEx = user32.NewProc("CreateIconFromResourceEx")
	procDestroyIcon         = user32.NewProc("DestroyIcon")
	procGetModuleHandleW    = kernel32.NewProc("GetModuleHandleW")
	procCreateMutexW        = kernel32.NewProc("CreateMutexW")
)

const (
	errorAlreadyExists = 183

	wmUser          = 0x0400
	wmTrayCallback  = wmUser + 1
	wmCommand       = 0x0111
	wmHotKey        = 0x0312
	wmDestroy       = 0x0002
	wmLButtonDblClk = 0x0203
	wmLButtonUp     = 0x0202
	wmRButtonUp     = 0x0205

	modAlt      = 0x0001
	modControl  = 0x0002
	modNoRepeat = 0x4000
	vkP         = 0x50
	hotkeyPause = 1

	nimAdd    = 0x00000000
	nimDelete = 0x00000002

	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004

	mfString    = 0x00000000
	mfSeparator = 0x00000800

	tpmRightButton = 0x0002
	tpmBottomAlign = 0x0020

	cmdOpenUI       = 1001
	cmdCopyPIN      = 1002
	cmdOpenReceived = 1003
	cmdTakeControl  = 1004
	cmdDisconnect   = 1005
	cmdQuit         = 1006
)

type wndClassExW struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     uintptr
	HIcon         uintptr
	HCursor       uintptr
	HbrBackground uintptr
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       uintptr
}

type msgStruct struct {
	Hwnd    uintptr
	Message uint32
	_pad0   uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      point
	_pad1   uint32
}

type notifyIconDataW struct {
	CbSize           uint32
	_pad0            uint32
	Hwnd             uintptr
	UID              uint32
	UFlags           uint32
	UCallbackMessage uint32
	_pad1            uint32
	HIcon            uintptr
	SzTip            [128]uint16
	DwState          uint32
	DwStateMask      uint32
	SzInfo           [256]uint16
	UVersion         uint32
	SzInfoTitle      [64]uint16
	DwInfoFlags      uint32
	GuidItem         [16]byte
	HBalloonIcon     uintptr
}

type TrayCallbacks struct {
	OnOpenUI        func()
	OnCopyPIN       func()
	OnOpenReceived  func()
	OnToggleControl func()
	OnDisconnectAll func()
	OnQuit          func()
}

type Tray struct {
	hwnd  uintptr
	hIcon uintptr
	nid   notifyIconDataW
	cb    TrayCallbacks
}

var activeTray *Tray

// AcquireSingleInstance returns (handle, true) if this is the primary instance,
// or (0, false) if AetherDesk is already running.
func AcquireSingleInstance(name string) (uintptr, bool) {
	ptr, _ := syscall.UTF16PtrFromString(name)
	h, _, err := procCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(ptr)))
	if h == 0 {
		return 0, true
	}
	if errno, ok := err.(syscall.Errno); ok && errno == errorAlreadyExists {
		_ = syscall.CloseHandle(syscall.Handle(h))
		return 0, false
	}
	return h, true
}

// WriteWakeFile persists the localhost wake URL so a second launch wakes our UI window cleanly.
func WriteWakeFile(dataDir, wakeURL string) {
	_ = os.WriteFile(filepath.Join(dataDir, ".wake"), []byte(wakeURL), 0600)
}

func RemoveWakeFile(dataDir string) {
	_ = os.Remove(filepath.Join(dataDir, ".wake"))
}

// WakeRunningInstance notifies an already-running AetherDesk instance to open its window.
func WakeRunningInstance(dataDir string) bool {
	b, err := os.ReadFile(filepath.Join(dataDir, ".wake"))
	if err != nil {
		return false
	}
	u := strings.TrimSpace(string(b))
	if !strings.HasPrefix(u, "http://127.0.0.1:") {
		return false
	}
	cli := &http.Client{Timeout: 2 * time.Second}
	resp, err := cli.Post(u, "text/plain", nil)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func createCustomTrayIcon() uintptr {
	pngBytes := RenderAppIconPNG(32)
	if len(pngBytes) > 0 && procCreateIconFromResEx.Find() == nil {
		h, _, _ := procCreateIconFromResEx.Call(
			uintptr(unsafe.Pointer(&pngBytes[0])),
			uintptr(len(pngBytes)),
			1,          // fIcon = TRUE
			0x00030000, // dwVer
			32, 32,
			0,
		)
		if h != 0 {
			return h
		}
	}
	hIcon, _, _ := procLoadIconW.Call(0, 32512)
	return hIcon
}

func RunTray(tooltip string, cb TrayCallbacks) *Tray {
	t := &Tray{cb: cb}
	activeTray = t
	ready := make(chan struct{})

	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		hInst, _, _ := procGetModuleHandleW.Call(0)
		className, _ := syscall.UTF16PtrFromString("AetherDeskTrayWindow")

		wndProc := syscall.NewCallback(func(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
			switch msg {
			case wmTrayCallback:
				switch uint32(lParam) {
				case wmLButtonDblClk, wmLButtonUp:
					if activeTray != nil && activeTray.cb.OnOpenUI != nil {
						go activeTray.cb.OnOpenUI()
					}
				case wmRButtonUp:
					showTrayMenu(hwnd)
				}
				return 0
			case wmHotKey:
				if uint32(wParam) == hotkeyPause && activeTray != nil && activeTray.cb.OnToggleControl != nil {
					go activeTray.cb.OnToggleControl()
				}
				return 0
			case wmCommand:
				switch uint32(wParam & 0xFFFF) {
				case cmdOpenUI:
					if activeTray != nil && activeTray.cb.OnOpenUI != nil {
						go activeTray.cb.OnOpenUI()
					}
				case cmdCopyPIN:
					if activeTray != nil && activeTray.cb.OnCopyPIN != nil {
						go activeTray.cb.OnCopyPIN()
					}
				case cmdOpenReceived:
					if activeTray != nil && activeTray.cb.OnOpenReceived != nil {
						go activeTray.cb.OnOpenReceived()
					}
				case cmdTakeControl:
					if activeTray != nil && activeTray.cb.OnToggleControl != nil {
						go activeTray.cb.OnToggleControl()
					}
				case cmdDisconnect:
					if activeTray != nil && activeTray.cb.OnDisconnectAll != nil {
						go activeTray.cb.OnDisconnectAll()
					}
				case cmdQuit:
					if activeTray != nil {
						activeTray.Remove()
						if activeTray.cb.OnQuit != nil {
							go activeTray.cb.OnQuit()
						}
					}
					_, _, _ = procPostQuitMessage.Call(0)
				}
				return 0
			case wmDestroy:
				_, _, _ = procPostQuitMessage.Call(0)
				return 0
			}
			ret, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
			return ret
		})

		wc := wndClassExW{
			CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			LpfnWndProc:   wndProc,
			HInstance:     hInst,
			LpszClassName: className,
		}
		_, _, _ = procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

		hwnd, _, _ := procCreateWindowExW.Call(
			0,
			uintptr(unsafe.Pointer(className)),
			uintptr(unsafe.Pointer(className)),
			0, 0, 0, 0, 0,
			0, 0, hInst, 0,
		)
		t.hwnd = hwnd
		t.hIcon = createCustomTrayIcon()

		t.nid = notifyIconDataW{
			CbSize:           uint32(unsafe.Sizeof(notifyIconDataW{})),
			Hwnd:             hwnd,
			UID:              1,
			UFlags:           nifMessage | nifIcon | nifTip,
			UCallbackMessage: wmTrayCallback,
			HIcon:            t.hIcon,
		}
		tipU16, _ := syscall.UTF16FromString(tooltip)
		copy(t.nid.SzTip[:], tipU16)

		_, _, _ = procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&t.nid)))
		// Global hotkey Ctrl+Alt+P: lets the host PC instantly take back / toggle remote control anytime!
		_, _, _ = procRegisterHotKey.Call(hwnd, hotkeyPause, modControl|modAlt|modNoRepeat, vkP)
		close(ready)

		var m msgStruct
		for {
			r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
			if int32(r) <= 0 {
				break
			}
			_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		}
	}()

	<-ready
	return t
}

func showTrayMenu(hwnd uintptr) {
	hMenu, _, _ := procCreatePopupMenu.Call()
	if hMenu == 0 {
		return
	}
	defer procDestroyMenu.Call(hMenu)

	addItem := func(id uintptr, label string) {
		p, _ := syscall.UTF16PtrFromString(label)
		_, _, _ = procAppendMenuW.Call(hMenu, mfString, id, uintptr(unsafe.Pointer(p)))
	}
	addItem(cmdOpenUI, "Open AetherDesk")
	addItem(cmdCopyPIN, "Copy 6-Digit Pair PIN")
	addItem(cmdOpenReceived, "Open Received Files")
	addItem(cmdTakeControl, "Take Back / Toggle Control (Ctrl+Alt+P)")
	_, _, _ = procAppendMenuW.Call(hMenu, mfSeparator, 0, 0)
	addItem(cmdDisconnect, "Disconnect All Sessions")
	addItem(cmdQuit, "Quit AetherDesk")

	var pt point
	_, _, _ = procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	_, _, _ = procSetForegroundWindow.Call(hwnd)
	_, _, _ = procTrackPopupMenu.Call(hMenu, tpmRightButton|tpmBottomAlign, uintptr(pt.X), uintptr(pt.Y), 0, hwnd, 0)
}

func (t *Tray) Remove() {
	if t != nil && t.hwnd != 0 {
		_, _, _ = procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&t.nid)))
	}
}

func (t *Tray) Close() {
	if t != nil && t.hwnd != 0 {
		_, _, _ = procUnregisterHotKey.Call(t.hwnd, hotkeyPause)
		t.Remove()
		if t.hIcon != 0 {
			_, _, _ = procDestroyIcon.Call(t.hIcon)
			t.hIcon = 0
		}
		_, _, _ = procPostMessageW.Call(t.hwnd, wmDestroy, 0, 0)
	}
}

func findAppBrowser() string {
	localApp := os.Getenv("LOCALAPPDATA")
	progFiles := os.Getenv("ProgramFiles")
	progFilesX86 := os.Getenv("ProgramFiles(x86)")

	candidates := []string{
		filepath.Join(progFilesX86, "Microsoft", "Edge", "Application", "msedge.exe"),
		filepath.Join(progFiles, "Microsoft", "Edge", "Application", "msedge.exe"),
		filepath.Join(localApp, "Microsoft", "Edge", "Application", "msedge.exe"),
		filepath.Join(progFiles, "Google", "Chrome", "Application", "chrome.exe"),
		filepath.Join(progFilesX86, "Google", "Chrome", "Application", "chrome.exe"),
		filepath.Join(localApp, "Google", "Chrome", "Application", "chrome.exe"),
		filepath.Join(progFiles, "BraveSoftware", "Brave-Browser", "Application", "brave.exe"),
		filepath.Join(localApp, "BraveSoftware", "Brave-Browser", "Application", "brave.exe"),
	}
	for _, bin := range candidates {
		if bin != "" {
			if info, err := os.Stat(bin); err == nil && !info.IsDir() {
				return bin
			}
		}
	}
	for _, name := range []string{"msedge.exe", "chrome.exe"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	return ""
}

func prepareCleanBrowserProfile(profileDir string) {
	_ = os.MkdirAll(filepath.Join(profileDir, "Default"), 0700)
	// Creating the "First Run" sentinel + Preferences suppresses Edge/Chrome welcome & sign-in popups!
	firstRunPath := filepath.Join(profileDir, "First Run")
	if _, err := os.Stat(firstRunPath); os.IsNotExist(err) {
		_ = os.WriteFile(firstRunPath, []byte{}, 0600)
	}
	prefsPath := filepath.Join(profileDir, "Default", "Preferences")
	if _, err := os.Stat(prefsPath); os.IsNotExist(err) {
		prefs := `{
  "browser": {
    "has_seen_welcome_page": true,
    "check_default_browser": false,
    "show_home_button": false
  },
  "edge": {
    "first_run_complete": true,
    "sidebar_enabled": false
  },
  "first_run_tabs": [],
  "sync": { "suppress_start": true },
  "distribution": {
    "skip_first_run_ui": true,
    "suppress_first_run_bubble": true,
    "do_not_create_desktop_shortcut": true,
    "do_not_create_quick_launch_shortcut": true
  }
}`
		_ = os.WriteFile(prefsPath, []byte(prefs), 0600)
	}
}

func LaunchAppWindow(url string, dataDir string) {
	if bin := findAppBrowser(); bin != "" {
		args := []string{
			"--app=" + url,
			"--window-size=1340,840",
			"--no-first-run",
			"--disable-fre",
			"--no-default-browser-check",
			"--disable-sync",
			"--disable-extensions",
			"--disable-component-update",
			"--disable-features=msEdgeFRE,msEdgeAccountConsistency,msEdgeSidebarV2,msEdgeSignInFirstRun,TranslateUI,OptimizationHints",
		}
		if dataDir != "" {
			profileDir := filepath.Join(dataDir, "ui-profile")
			prepareCleanBrowserProfile(profileDir)
			args = append(args, "--user-data-dir="+profileDir)
		}
		// Never set HideWindow: true here — SW_HIDE hides the newly created browser window!
		cmd := exec.Command(bin, args...)
		if err := cmd.Start(); err == nil {
			return
		}
	}
	// Fallback: open in the system's default browser with SW_SHOWNORMAL (1)
	verb, _ := syscall.UTF16PtrFromString("open")
	target, _ := syscall.UTF16PtrFromString(url)
	_, _, _ = procShellExecuteW.Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(target)), 0, 0, 1)
}

func OpenFolder(path string) {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	cmd := exec.Command("explorer.exe", abs)
	_ = cmd.Start()
}

// ShowErrorDialog displays a native Windows message box so fatal startup errors are never silent.
func ShowErrorDialog(title, message string) {
	t, _ := syscall.UTF16PtrFromString(title)
	m, _ := syscall.UTF16PtrFromString(message)
	const mbIconError = 0x00000010
	_, _, _ = procMessageBoxW.Call(0, uintptr(unsafe.Pointer(m)), uintptr(unsafe.Pointer(t)), mbIconError)
}

// AddLANFirewallRules prompts UAC once (only when user explicitly clicks the Firewall Helper button)
// to allow AetherDesk's UDP discovery & TCP TLS ports through Windows Firewall.
func AddLANFirewallRules(discoveryPort, servicePort int) error {
	verb, _ := syscall.UTF16PtrFromString("runas")
	exe, _ := syscall.UTF16PtrFromString("powershell.exe")
	script := fmt.Sprintf(
		`-NoProfile -Command "netsh advfirewall firewall delete rule name='AetherDesk LAN Discovery' 2>$null; `+
			`netsh advfirewall firewall delete rule name='AetherDesk Encrypted Link' 2>$null; `+
			`netsh advfirewall firewall delete rule name='AetherDesk Fast UDP Media' 2>$null; `+
			`netsh advfirewall firewall add rule name='AetherDesk LAN Discovery' dir=in action=allow protocol=UDP localport=%d profile=private,domain; `+
			`netsh advfirewall firewall add rule name='AetherDesk Encrypted Link' dir=in action=allow protocol=TCP localport=%d profile=private,domain; `+
			`netsh advfirewall firewall add rule name='AetherDesk Fast UDP Media' dir=in action=allow protocol=UDP localport=%d profile=private,domain"`,
		discoveryPort, servicePort, servicePort,
	)
	args, _ := syscall.UTF16PtrFromString(script)
	r, _, _ := procShellExecuteW.Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(exe)), uintptr(unsafe.Pointer(args)), 0, 0)
	if r <= 32 {
		return fmt.Errorf("firewall elevation cancelled or failed (code %d)", r)
	}
	return nil
}
