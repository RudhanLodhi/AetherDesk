//go:build windows

package winapi

import (
	"fmt"
	"math"
	"unicode/utf16"
	"unsafe"
)

var (
	procSendInput        = user32.NewProc("SendInput")
	procMapVirtualKeyW   = user32.NewProc("MapVirtualKeyW")
	procGetLogicalDrives = kernel32.NewProc("GetLogicalDrives")
)

const (
	inputMouse    = 0
	inputKeyboard = 1

	mouseEventMove        = 0x0001
	mouseEventLeftDown    = 0x0002
	mouseEventLeftUp      = 0x0004
	mouseEventRightDown   = 0x0008
	mouseEventRightUp     = 0x0010
	mouseEventMiddleDown  = 0x0020
	mouseEventMiddleUp    = 0x0040
	mouseEventWheel       = 0x0800
	mouseEventHWheel      = 0x1000
	mouseEventVirtualDesk = 0x4000
	mouseEventAbsolute    = 0x8000

	keyEventExtendedKey = 0x0001
	keyEventKeyUp       = 0x0002
	keyEventUnicode     = 0x0004
	keyEventScanCode    = 0x0008
)

type winMouseInput struct {
	Type        uint32
	_pad0       uint32
	Dx          int32
	Dy          int32
	MouseData   uint32
	DwFlags     uint32
	Time        uint32
	_pad1       uint32
	DwExtraInfo uintptr
}

type winKeybdInput struct {
	Type        uint32
	_pad0       uint32
	WVk         uint16
	WScan       uint16
	DwFlags     uint32
	Time        uint32
	_pad1       uint32
	DwExtraInfo uintptr
	_pad2       [8]byte
}

func sendMouseRaw(mi winMouseInput) {
	mi.Type = inputMouse
	_, _, _ = procSendInput.Call(1, uintptr(unsafe.Pointer(&mi)), unsafe.Sizeof(mi))
}

func sendKeyRaw(ki winKeybdInput) {
	ki.Type = inputKeyboard
	_, _, _ = procSendInput.Call(1, uintptr(unsafe.Pointer(&ki)), unsafe.Sizeof(ki))
}

// ListLogicalDrives uses Win32 GetLogicalDrives bitmask (instant, never triggers optical/card reader prompts).
func ListLogicalDrives() []string {
	mask, _, _ := procGetLogicalDrives.Call()
	var drives []string
	for i := 0; i < 26; i++ {
		if (mask & (1 << uint(i))) != 0 {
			drives = append(drives, fmt.Sprintf("%c:\\", 'A'+i))
		}
	}
	return drives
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
	vx, vy, vw, vh := VirtualDesktopBounds()
	if vw <= 1 || vh <= 1 {
		return
	}
	px := float64(mon.X) + nx*float64(mon.Width-1)
	py := float64(mon.Y) + ny*float64(mon.Height-1)

	absX := int32(math.Round(((px - float64(vx)) * 65535.0) / float64(vw-1)))
	absY := int32(math.Round(((py - float64(vy)) * 65535.0) / float64(vh-1)))

	sendMouseRaw(winMouseInput{
		Dx:      absX,
		Dy:      absY,
		DwFlags: mouseEventMove | mouseEventAbsolute | mouseEventVirtualDesk,
	})
}

// MoveMouseRelative injects raw relative mouse deltas (used by Gaming / Pointer Lock 3D FPS mode).
func MoveMouseRelative(dx, dy int) {
	if dx == 0 && dy == 0 {
		return
	}
	sendMouseRaw(winMouseInput{
		Dx:      int32(dx),
		Dy:      int32(dy),
		DwFlags: mouseEventMove,
	})
}

func MouseButton(mon Monitor, nx, ny float64, button int, down bool) {
	if nx >= 0 && ny >= 0 {
		MoveMouseNormalized(mon, nx, ny)
	}
	var flag uint32
	switch button {
	case 0:
		if down {
			flag = mouseEventLeftDown
		} else {
			flag = mouseEventLeftUp
		}
	case 1:
		if down {
			flag = mouseEventMiddleDown
		} else {
			flag = mouseEventMiddleUp
		}
	case 2:
		if down {
			flag = mouseEventRightDown
		} else {
			flag = mouseEventRightUp
		}
	default:
		return
	}
	sendMouseRaw(winMouseInput{DwFlags: flag})
}

func MouseButtonUp(button int) {
	MouseButton(Monitor{}, -1, -1, button, false)
}

func MouseWheel(deltaX, deltaY int) {
	if deltaY != 0 {
		sendMouseRaw(winMouseInput{
			MouseData: uint32(int32(deltaY)),
			DwFlags:   mouseEventWheel,
		})
	}
	if deltaX != 0 {
		sendMouseRaw(winMouseInput{
			MouseData: uint32(int32(deltaX)),
			DwFlags:   mouseEventHWheel,
		})
	}
}

type vkInfo struct {
	vk  uint16
	ext bool
}

var jsCodeToVK = map[string]vkInfo{
	"Backspace":           {0x08, false},
	"Tab":                 {0x09, false},
	"Enter":               {0x0D, false},
	"NumpadEnter":         {0x0D, true},
	"ShiftLeft":           {0xA0, false},
	"ShiftRight":          {0xA1, false},
	"ControlLeft":         {0xA2, false},
	"ControlRight":        {0xA3, true},
	"AltLeft":             {0xA4, false},
	"AltRight":            {0xA5, true},
	"Pause":               {0x13, false},
	"CapsLock":            {0x14, false},
	"Escape":              {0x1B, false},
	"Space":               {0x20, false},
	"PageUp":              {0x21, true},
	"PageDown":            {0x22, true},
	"End":                 {0x23, true},
	"Home":                {0x24, true},
	"ArrowLeft":           {0x25, true},
	"ArrowUp":             {0x26, true},
	"ArrowRight":          {0x27, true},
	"ArrowDown":           {0x28, true},
	"PrintScreen":         {0x2C, true},
	"Insert":              {0x2D, true},
	"Delete":              {0x2E, true},
	"Digit0":              {0x30, false},
	"Digit1":              {0x31, false},
	"Digit2":              {0x32, false},
	"Digit3":              {0x33, false},
	"Digit4":              {0x34, false},
	"Digit5":              {0x35, false},
	"Digit6":              {0x36, false},
	"Digit7":              {0x37, false},
	"Digit8":              {0x38, false},
	"Digit9":              {0x39, false},
	"KeyA":                {0x41, false},
	"KeyB":                {0x42, false},
	"KeyC":                {0x43, false},
	"KeyD":                {0x44, false},
	"KeyE":                {0x45, false},
	"KeyF":                {0x46, false},
	"KeyG":                {0x47, false},
	"KeyH":                {0x48, false},
	"KeyI":                {0x49, false},
	"KeyJ":                {0x4A, false},
	"KeyK":                {0x4B, false},
	"KeyL":                {0x4C, false},
	"KeyM":                {0x4D, false},
	"KeyN":                {0x4E, false},
	"KeyO":                {0x4F, false},
	"KeyP":                {0x50, false},
	"KeyQ":                {0x51, false},
	"KeyR":                {0x52, false},
	"KeyS":                {0x53, false},
	"KeyT":                {0x54, false},
	"KeyU":                {0x55, false},
	"KeyV":                {0x56, false},
	"KeyW":                {0x57, false},
	"KeyX":                {0x58, false},
	"KeyY":                {0x59, false},
	"KeyZ":                {0x5A, false},
	"MetaLeft":            {0x5B, true},
	"MetaRight":           {0x5C, true},
	"ContextMenu":         {0x5D, true},
	"Numpad0":             {0x60, false},
	"Numpad1":             {0x61, false},
	"Numpad2":             {0x62, false},
	"Numpad3":             {0x63, false},
	"Numpad4":             {0x64, false},
	"Numpad5":             {0x65, false},
	"Numpad6":             {0x66, false},
	"Numpad7":             {0x67, false},
	"Numpad8":             {0x68, false},
	"Numpad9":             {0x69, false},
	"NumpadMultiply":      {0x6A, false},
	"NumpadAdd":           {0x6B, false},
	"NumpadSubtract":      {0x6D, false},
	"NumpadDecimal":       {0x6E, false},
	"NumpadDivide":        {0x6F, true},
	"F1":                  {0x70, false},
	"F2":                  {0x71, false},
	"F3":                  {0x72, false},
	"F4":                  {0x73, false},
	"F5":                  {0x74, false},
	"F6":                  {0x75, false},
	"F7":                  {0x76, false},
	"F8":                  {0x77, false},
	"F9":                  {0x78, false},
	"F10":                 {0x79, false},
	"F11":                 {0x7A, false},
	"F12":                 {0x7B, false},
	"NumLock":             {0x90, true},
	"ScrollLock":          {0x91, false},
	"BrowserBack":         {0xA6, true},
	"BrowserForward":      {0xA7, true},
	"AudioVolumeMute":     {0xAD, true},
	"AudioVolumeDown":     {0xAE, true},
	"AudioVolumeUp":       {0xAF, true},
	"MediaTrackNext":      {0xB0, true},
	"MediaTrackPrevious":  {0xB1, true},
	"MediaStop":           {0xB2, true},
	"MediaPlayPause":      {0xB3, true},
	"Semicolon":           {0xBA, false},
	"Equal":               {0xBB, false},
	"Comma":               {0xBC, false},
	"Minus":               {0xBD, false},
	"Period":              {0xBE, false},
	"Slash":               {0xBF, false},
	"Backquote":           {0xC0, false},
	"BracketLeft":         {0xDB, false},
	"Backslash":           {0xDC, false},
	"BracketRight":        {0xDD, false},
	"Quote":               {0xDE, false},
	"IntlBackslash":       {0xE2, false},
}

func KeyEvent(code string, down bool) {
	info, ok := jsCodeToVK[code]
	if !ok {
		return
	}
	var flags uint32
	if info.ext {
		flags |= keyEventExtendedKey
	}
	if !down {
		flags |= keyEventKeyUp
	}

	// Use hardware scan codes (KEYEVENTF_SCANCODE via MapVirtualKeyW) for all physical keys
	// so fullscreen DirectInput / Raw Input games (WASD, Space, Shift, Esc, Arrows, etc.)
	// register every key press reliably alongside normal Windows desktop apps!
	// Keep VK-based injection for Win/Meta and media keys that have no standard Set-1 scancode.
	isSpecialVK := info.vk == 0x5B || info.vk == 0x5C || info.vk == 0x5D ||
		(info.vk >= 0xA6 && info.vk <= 0xB7) || info.vk == 0x13 || info.vk == 0x2C
	if !isSpecialVK {
		scan, _, _ := procMapVirtualKeyW.Call(uintptr(info.vk), 0) // MAPVK_VK_TO_VSC
		if scan != 0 {
			sendKeyRaw(winKeybdInput{
				WVk:     0,
				WScan:   uint16(scan),
				DwFlags: flags | keyEventScanCode,
			})
			return
		}
	}
	sendKeyRaw(winKeybdInput{
		WVk:     info.vk,
		DwFlags: flags,
	})
}

func SendKeyCombo(codes []string) {
	for _, c := range codes {
		KeyEvent(c, true)
	}
	for i := len(codes) - 1; i >= 0; i-- {
		KeyEvent(codes[i], false)
	}
}

func TypeUnicode(text string) {
	units := utf16.Encode([]rune(text))
	for _, u := range units {
		sendKeyRaw(winKeybdInput{WScan: u, DwFlags: keyEventUnicode})
		sendKeyRaw(winKeybdInput{WScan: u, DwFlags: keyEventUnicode | keyEventKeyUp})
	}
}
