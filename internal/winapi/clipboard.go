package winapi

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"image"
	"image/png"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"
)

var (
	kernel32 = syscall.NewLazyDLL("kernel32.dll")

	procOpenClipboard              = user32.NewProc("OpenClipboard")
	procCloseClipboard             = user32.NewProc("CloseClipboard")
	procEmptyClipboard             = user32.NewProc("EmptyClipboard")
	procGetClipboardData           = user32.NewProc("GetClipboardData")
	procSetClipboardData           = user32.NewProc("SetClipboardData")
	procIsClipboardFormatAvailable = user32.NewProc("IsClipboardFormatAvailable")
	procGetClipboardSequenceNumber = user32.NewProc("GetClipboardSequenceNumber")

	procGlobalAlloc  = kernel32.NewProc("GlobalAlloc")
	procGlobalLock   = kernel32.NewProc("GlobalLock")
	procGlobalUnlock = kernel32.NewProc("GlobalUnlock")
	procGlobalSize   = kernel32.NewProc("GlobalSize")
	procGlobalFree   = kernel32.NewProc("GlobalFree")
)

const (
	cfUnicodeText = 13
	cfDIB         = 8
	gmemMoveable  = 0x0002

	maxClipboardImageBytes = 6 * 1024 * 1024
)

type ClipboardItem struct {
	Kind string // "text" or "image"
	Text string
	PNG  []byte
	Hash string
}

// Dedicated clipboard owner thread + hidden HWND_MESSAGE window.
// Win32 REQUIRES a valid non-NULL HWND passed to OpenClipboard(hwnd) before EmptyClipboard + SetClipboardData;
// passing NULL causes SetClipboardData to fail on Windows!
type clipWriteJob struct {
	kind  string
	text  string
	png   []byte
	errCh chan error
}

var (
	clipWorkerOnce sync.Once
	clipJobCh      chan clipWriteJob
)

func ensureClipWorker() {
	clipWorkerOnce.Do(func() {
		clipJobCh = make(chan clipWriteJob, 16)
		ready := make(chan struct{})
		go func() {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()

			hInst, _, _ := procGetModuleHandleW.Call(0)
			clsName, _ := syscall.UTF16PtrFromString("AetherDeskClipOwner")
			wc := wndClassExW{
				CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
				LpfnWndProc:   procDefWindowProcW.Addr(),
				HInstance:     hInst,
				LpszClassName: clsName,
			}
			_, _, _ = procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

			// Normal hidden top-level window (NOT HWND_MESSAGE, which can get ERROR_ACCESS_DENIED
			// on Windows 11 when csrss/Snipping Tool owns the clipboard!)
			hwnd, _, _ := procCreateWindowExW.Call(
				0,
				uintptr(unsafe.Pointer(clsName)),
				uintptr(unsafe.Pointer(clsName)),
				0, 0, 0, 0, 0,
				0, 0, hInst, 0,
			)
			close(ready)

			for job := range clipJobCh {
				if job.kind == "text" {
					job.errCh <- writeClipboardTextWithHwnd(hwnd, job.text)
				} else if job.kind == "image" {
					job.errCh <- writeClipboardPNGWithHwnd(hwnd, job.png)
				} else {
					job.errCh <- nil
				}
			}
		}()
		<-ready
	})
}

type ClipboardMonitor struct {
	mu              sync.Mutex
	lastSeq         uint32
	lastAppliedHash string
	stopCh          chan struct{}
	onChange        func(item ClipboardItem)
}

func ComputeClipboardHash(kind string, data []byte) string {
	h := sha256.New()
	h.Write([]byte(kind))
	h.Write([]byte("|"))
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil))
}

func NewClipboardMonitor(onChange func(item ClipboardItem)) *ClipboardMonitor {
	ensureClipWorker()
	seq, _, _ := procGetClipboardSequenceNumber.Call()
	return &ClipboardMonitor{
		lastSeq:  uint32(seq),
		stopCh:   make(chan struct{}),
		onChange: onChange,
	}
}

func (m *ClipboardMonitor) Start() {
	go func() {
		// Fast 150ms polling makes Ctrl+C on PC -> Ctrl+V on Laptop feel instantaneous!
		ticker := time.NewTicker(150 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-m.stopCh:
				return
			case <-ticker.C:
				seqRet, _, _ := procGetClipboardSequenceNumber.Call()
				seq := uint32(seqRet)
				m.mu.Lock()
				changed := seq != m.lastSeq
				m.mu.Unlock()
				if !changed {
					continue
				}
				item, status := readClipboardWithRetry()
				if status == clipBusy {
					continue
				}
				m.mu.Lock()
				m.lastSeq = seq
				if status != clipOK {
					m.mu.Unlock()
					continue
				}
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

	var err error
	if item.Kind == "text" {
		err = WriteClipboardText(item.Text)
	} else if item.Kind == "image" && len(item.PNG) > 0 {
		err = WriteClipboardPNG(item.PNG)
	}

	seqRet, _, _ := procGetClipboardSequenceNumber.Call()
	m.mu.Lock()
	m.lastSeq = uint32(seqRet)
	m.mu.Unlock()
	return err
}

type clipReadStatus int

const (
	clipEmpty clipReadStatus = iota
	clipBusy
	clipOK
)

func openClipboardWithRetry(hwnd uintptr, attempts int) (bool, error) {
	var lastErr error
	for i := 0; i < attempts; i++ {
		r, _, err := procOpenClipboard.Call(hwnd)
		if r != 0 {
			return true, nil
		}
		lastErr = err
		time.Sleep(15 * time.Millisecond)
	}
	return false, lastErr
}

func ReadClipboard() (ClipboardItem, bool) {
	item, st := readClipboardWithRetry()
	return item, st == clipOK
}

func readClipboardWithRetry() (ClipboardItem, clipReadStatus) {
	if ok, _ := openClipboardWithRetry(0, 10); !ok {
		return ClipboardItem{}, clipBusy
	}
	defer procCloseClipboard.Call()

	if avail, _, _ := procIsClipboardFormatAvailable.Call(cfUnicodeText); avail != 0 {
		hMem, _, _ := procGetClipboardData.Call(cfUnicodeText)
		if hMem != 0 {
			ptr, _, _ := procGlobalLock.Call(hMem)
			if ptr != 0 {
				size, _, _ := procGlobalSize.Call(hMem)
				maxChars := int(size / 2)
				if maxChars > 0 {
					if maxChars > 2*1024*1024 {
						maxChars = 2 * 1024 * 1024
					}
					u16 := unsafe.Slice((*uint16)(unsafe.Pointer(ptr)), maxChars)
					n := 0
					for n < len(u16) && u16[n] != 0 {
						n++
					}
					text := string(utf16.Decode(u16[:n]))
					_, _, _ = procGlobalUnlock.Call(hMem)
					if text != "" {
						return ClipboardItem{
							Kind: "text",
							Text: text,
							Hash: ComputeClipboardHash("text", []byte(text)),
						}, clipOK
					}
				} else {
					_, _, _ = procGlobalUnlock.Call(hMem)
				}
			}
		}
	}

	if avail, _, _ := procIsClipboardFormatAvailable.Call(cfDIB); avail != 0 {
		hMem, _, _ := procGetClipboardData.Call(cfDIB)
		if hMem != 0 {
			ptr, _, _ := procGlobalLock.Call(hMem)
			if ptr != 0 {
				size, _, _ := procGlobalSize.Call(hMem)
				if size > 40 && size <= 48*1024*1024 {
					raw := make([]byte, size)
					copy(raw, unsafe.Slice((*byte)(unsafe.Pointer(ptr)), size))
					_, _, _ = procGlobalUnlock.Call(hMem)
					if pngBytes, ok := dibToPNG(raw); ok && len(pngBytes) <= maxClipboardImageBytes {
						return ClipboardItem{
							Kind: "image",
							PNG:  pngBytes,
							Hash: ComputeClipboardHash("image", pngBytes),
						}, clipOK
					}
				} else {
					_, _, _ = procGlobalUnlock.Call(hMem)
				}
			}
		}
	}

	return ClipboardItem{}, clipEmpty
}

func WriteClipboardText(text string) error {
	ensureClipWorker()
	errCh := make(chan error, 1)
	clipJobCh <- clipWriteJob{kind: "text", text: text, errCh: errCh}
	return <-errCh
}

func WriteClipboardPNG(pngBytes []byte) error {
	ensureClipWorker()
	errCh := make(chan error, 1)
	clipJobCh <- clipWriteJob{kind: "image", png: pngBytes, errCh: errCh}
	return <-errCh
}

func writeClipboardTextWithHwnd(hwnd uintptr, text string) error {
	if ok, err := openClipboardWithRetry(hwnd, 6); !ok {
		if hwnd == 0 {
			return err
		}
		if ok2, err2 := openClipboardWithRetry(0, 10); !ok2 {
			return fmt.Errorf("OpenClipboard(hwnd=0x%x): %v; OpenClipboard(0): %v", hwnd, err, err2)
		}
	}
	defer procCloseClipboard.Call()
	_, _, _ = procEmptyClipboard.Call()

	u16 := utf16.Encode([]rune(text))
	u16 = append(u16, 0)
	byteLen := uintptr(len(u16) * 2)

	hMem, _, err := procGlobalAlloc.Call(gmemMoveable, byteLen)
	if hMem == 0 {
		return err
	}
	ptr, _, err := procGlobalLock.Call(hMem)
	if ptr == 0 {
		_, _, _ = procGlobalFree.Call(hMem)
		return err
	}
	dst := unsafe.Slice((*uint16)(unsafe.Pointer(ptr)), len(u16))
	copy(dst, u16)
	_, _, _ = procGlobalUnlock.Call(hMem)

	ret, _, err := procSetClipboardData.Call(cfUnicodeText, hMem)
	if ret == 0 {
		_, _, _ = procGlobalFree.Call(hMem)
		return err
	}
	return nil
}

func writeClipboardPNGWithHwnd(hwnd uintptr, pngBytes []byte) error {
	dib, ok := pngToDIB(pngBytes)
	if !ok {
		return nil
	}
	if ok, err := openClipboardWithRetry(hwnd, 6); !ok {
		if hwnd == 0 {
			return err
		}
		if ok2, err2 := openClipboardWithRetry(0, 10); !ok2 {
			return fmt.Errorf("OpenClipboard(hwnd=0x%x): %v; OpenClipboard(0): %v", hwnd, err, err2)
		}
	}
	defer procCloseClipboard.Call()
	_, _, _ = procEmptyClipboard.Call()

	hMem, _, err := procGlobalAlloc.Call(gmemMoveable, uintptr(len(dib)))
	if hMem == 0 {
		return err
	}
	ptr, _, err := procGlobalLock.Call(hMem)
	if ptr == 0 {
		_, _, _ = procGlobalFree.Call(hMem)
		return err
	}
	copy(unsafe.Slice((*byte)(unsafe.Pointer(ptr)), len(dib)), dib)
	_, _, _ = procGlobalUnlock.Call(hMem)

	ret, _, err := procSetClipboardData.Call(cfDIB, hMem)
	if ret == 0 {
		_, _, _ = procGlobalFree.Call(hMem)
		return err
	}
	return nil
}

func dibToPNG(dib []byte) ([]byte, bool) {
	if len(dib) < 40 {
		return nil, false
	}
	hdrSize := int(binary.LittleEndian.Uint32(dib[0:4]))
	w := int(int32(binary.LittleEndian.Uint32(dib[4:8])))
	hRaw := int(int32(binary.LittleEndian.Uint32(dib[8:12])))
	bpp := int(binary.LittleEndian.Uint16(dib[14:16]))
	comp := binary.LittleEndian.Uint32(dib[16:20])

	if w <= 0 || w > 8192 || hRaw == 0 {
		return nil, false
	}
	topDown := hRaw < 0
	h := hRaw
	if topDown {
		h = -h
	}
	if h > 8192 || (bpp != 24 && bpp != 32) {
		return nil, false
	}
	pixOff := hdrSize
	if comp == 3 && hdrSize == 40 {
		pixOff += 12
	}
	rowStride := ((w*bpp + 31) / 32) * 4
	if pixOff+rowStride*h > len(dib) {
		return nil, false
	}

	step := 1
	if w > 2200 || h > 2200 {
		step = 2
	}
	outW, outH := (w+step-1)/step, (h+step-1)/step

	img := image.NewRGBA(image.Rect(0, 0, outW, outH))
	bppBytes := bpp / 8
	for y := 0; y < outH; y++ {
		sy := y * step
		srcY := h - 1 - sy
		if topDown {
			srcY = sy
		}
		srcRow := pixOff + srcY*rowStride
		dstRow := y * img.Stride
		for x := 0; x < outW; x++ {
			si := srcRow + (x*step)*bppBytes
			di := dstRow + x*4
			img.Pix[di] = dib[si+2]
			img.Pix[di+1] = dib[si+1]
			img.Pix[di+2] = dib[si]
			img.Pix[di+3] = 255
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, false
	}
	return buf.Bytes(), true
}

func pngToDIB(pngBytes []byte) ([]byte, bool) {
	img, err := png.Decode(bytes.NewReader(pngBytes))
	if err != nil {
		return nil, false
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 || w > 8192 || h > 8192 {
		return nil, false
	}
	rowStride := w * 4
	dib := make([]byte, 40+rowStride*h)
	binary.LittleEndian.PutUint32(dib[0:4], 40)
	binary.LittleEndian.PutUint32(dib[4:8], uint32(int32(w)))
	binary.LittleEndian.PutUint32(dib[8:12], uint32(int32(h)))
	binary.LittleEndian.PutUint16(dib[12:14], 1)
	binary.LittleEndian.PutUint16(dib[14:16], 32)
	binary.LittleEndian.PutUint32(dib[16:20], biRGB)
	binary.LittleEndian.PutUint32(dib[20:24], uint32(rowStride*h))

	for y := 0; y < h; y++ {
		dstY := h - 1 - y
		dstRow := 40 + dstY*rowStride
		for x := 0; x < w; x++ {
			r, g, bl, a := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
			di := dstRow + x*4
			dib[di] = byte(bl >> 8)
			dib[di+1] = byte(g >> 8)
			dib[di+2] = byte(r >> 8)
			dib[di+3] = byte(a >> 8)
		}
	}
	return dib, true
}
