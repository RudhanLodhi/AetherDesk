//go:build linux

package winapi

import (
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// ListLogicalDrives on Linux returns root (/), Home, and mounted external volumes under /mnt and /media.
func ListLogicalDrives() []string {
	drives := []string{"/"}
	if home, err := os.UserHomeDir(); err == nil && home != "" && home != "/" {
		drives = append(drives, home)
	}
	for _, base := range []string{"/mnt", "/media", "/run/media"} {
		entries, err := os.ReadDir(base)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() {
				p := filepath.Join(base, e.Name())
				drives = append(drives, p)
			}
		}
	}
	return drives
}

func useYdotool() bool {
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		if _, err := exec.LookPath("ydotool"); err == nil {
			return true
		}
	}
	return false
}

func runXdotool(args ...string) {
	if _, err := exec.LookPath("xdotool"); err == nil {
		_ = exec.Command("xdotool", args...).Run()
	}
}

func MoveMouseNormalized(mon Monitor, nx, ny float64) {
	if nx < 0 {
		nx = 0
	} else if nx > 1 {
		nx = 1
	}
	if ny < 0 {
		ny = 0
	} else if ny > 1 {
		ny = 1
	}
	px := int(math.Round(float64(mon.X) + nx*float64(mon.Width-1)))
	py := int(math.Round(float64(mon.Y) + ny*float64(mon.Height-1)))

	if useYdotool() {
		_ = exec.Command("ydotool", "mousemove", "--absolute", "-x", strconv.Itoa(px), "-y", strconv.Itoa(py)).Run()
		return
	}
	runXdotool("mousemove", "--sync", strconv.Itoa(px), strconv.Itoa(py))
}

func MoveMouseRelative(dx, dy int) {
	if dx == 0 && dy == 0 {
		return
	}
	if useYdotool() {
		_ = exec.Command("ydotool", "mousemove", "-x", strconv.Itoa(dx), "-y", strconv.Itoa(dy)).Run()
		return
	}
	runXdotool("mousemove_relative", "--", strconv.Itoa(dx), strconv.Itoa(dy))
}

func MouseButton(mon Monitor, nx, ny float64, button int, down bool) {
	if nx >= 0 && ny >= 0 {
		MoveMouseNormalized(mon, nx, ny)
	}
	xBtn := "1"
	switch button {
	case 0:
		xBtn = "1"
	case 1:
		xBtn = "2"
	case 2:
		xBtn = "3"
	default:
		return
	}

	if useYdotool() {
		// ydotool click hex codes: left=0x40/0x80, right=0x41/0x81, middle=0x42/0x82
		base := 0x00
		if button == 2 {
			base = 0x01
		} else if button == 1 {
			base = 0x02
		}
		code := 0x80 | base
		if down {
			code = 0x40 | base
		}
		_ = exec.Command("ydotool", "click", fmt.Sprintf("0x%02X", code)).Run()
		return
	}

	if down {
		runXdotool("mousedown", xBtn)
	} else {
		runXdotool("mouseup", xBtn)
	}
}

func MouseButtonUp(button int) {
	MouseButton(Monitor{}, -1, -1, button, false)
}

func MouseWheel(deltaX, deltaY int) {
	if deltaY != 0 {
		btn := "4" // scroll up
		if deltaY < 0 {
			btn = "5" // scroll down
		}
		steps := int(math.Abs(float64(deltaY)) / 120)
		if steps < 1 {
			steps = 1
		}
		if steps > 5 {
			steps = 5
		}
		runXdotool("click", "--repeat", strconv.Itoa(steps), btn)
	}
	if deltaX != 0 {
		btn := "7"
		if deltaX < 0 {
			btn = "6"
		}
		runXdotool("click", btn)
	}
}

var jsCodeToX11Keysym = map[string]string{
	"Backspace":      "BackSpace",
	"Tab":            "Tab",
	"Enter":          "Return",
	"NumpadEnter":    "KP_Enter",
	"ShiftLeft":      "Shift_L",
	"ShiftRight":     "Shift_R",
	"ControlLeft":    "Control_L",
	"ControlRight":   "Control_R",
	"AltLeft":        "Alt_L",
	"AltRight":       "Alt_R",
	"Pause":          "Pause",
	"CapsLock":       "Caps_Lock",
	"Escape":         "Escape",
	"Space":          "space",
	"PageUp":         "Prior",
	"PageDown":       "Next",
	"End":            "End",
	"Home":           "Home",
	"ArrowLeft":      "Left",
	"ArrowUp":        "Up",
	"ArrowRight":     "Right",
	"ArrowDown":      "Down",
	"PrintScreen":    "Print",
	"Insert":         "Insert",
	"Delete":         "Delete",
	"MetaLeft":       "Super_L",
	"MetaRight":      "Super_R",
	"ContextMenu":    "Menu",
	"Semicolon":      "semicolon",
	"Equal":          "equal",
	"Comma":          "comma",
	"Minus":          "minus",
	"Period":         "period",
	"Slash":          "slash",
	"Backquote":      "grave",
	"BracketLeft":    "bracketleft",
	"Backslash":      "backslash",
	"BracketRight":   "bracketright",
	"Quote":          "apostrophe",
	"NumpadMultiply": "KP_Multiply",
	"NumpadAdd":      "KP_Add",
	"NumpadSubtract": "KP_Subtract",
	"NumpadDecimal":  "KP_Decimal",
	"NumpadDivide":   "KP_Divide",
}

func resolveX11Keysym(code string) string {
	if sym, ok := jsCodeToX11Keysym[code]; ok {
		return sym
	}
	if strings.HasPrefix(code, "Key") && len(code) == 4 {
		return strings.ToLower(code[3:4])
	}
	if strings.HasPrefix(code, "Digit") && len(code) == 6 {
		return code[5:6]
	}
	if strings.HasPrefix(code, "Numpad") && len(code) == 7 {
		return "KP_" + code[6:7]
	}
	if strings.HasPrefix(code, "F") && len(code) <= 3 {
		return code
	}
	return ""
}

func KeyEvent(code string, down bool) {
	sym := resolveX11Keysym(code)
	if sym == "" {
		return
	}
	if down {
		runXdotool("keydown", sym)
	} else {
		runXdotool("keyup", sym)
	}
}

func SendKeyCombo(codes []string) {
	syms := make([]string, 0, len(codes))
	for _, c := range codes {
		if s := resolveX11Keysym(c); s != "" {
			syms = append(syms, s)
		}
	}
	if len(syms) == 0 {
		return
	}
	runXdotool("key", strings.Join(syms, "+"))
}

func TypeUnicode(text string) {
	if text == "" {
		return
	}
	if useYdotool() {
		_ = exec.Command("ydotool", "type", "--", text).Run()
		return
	}
	runXdotool("type", "--clearmodifiers", "--", text)
}
