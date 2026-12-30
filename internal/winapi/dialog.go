package winapi

import (
	"errors"
	"fmt"
	"runtime"
	"syscall"
	"unsafe"

	"github.com/go-ole/go-ole"
)

var (
	clsidFileOpenDialog = ole.NewGUID("{dc1c5a9c-e88a-4dde-a5a1-60f82a20aef7}")
	iidIFileOpenDialog  = ole.NewGUID("{d57c7288-d4ad-4768-be02-9d969532d960}")
	winmmDLL            = syscall.NewLazyDLL("winmm.dll")
	procTimeBeginPeriod = winmmDLL.NewProc("timeBeginPeriod")
	procTimeEndPeriod   = winmmDLL.NewProc("timeEndPeriod")
)

const (
	fosPickFolders     = 0x00000020
	fosForceFileSystem = 0x00000040
	fosPathMustExist   = 0x00000800
	sigdnFileSysPath   = 0x80058000
)

var ErrDialogCancelled = errors.New("folder selection cancelled")

// SetHighResTimer switches Windows system timer resolution from 15.6ms to 1ms
// so 60 FPS (16.6ms) streaming frame pacing has zero OS timer-quantization jitter.
func SetHighResTimer() {
	if procTimeBeginPeriod.Find() == nil {
		_, _, _ = procTimeBeginPeriod.Call(1)
	}
}

// RestoreHighResTimer releases the 1ms Windows multimedia timer request on shutdown.
func RestoreHighResTimer() {
	if procTimeEndPeriod.Find() == nil {
		_, _, _ = procTimeEndPeriod.Call(1)
	}
}

// PickFolderDialog displays the native Windows 10/11 File Explorer folder picker dialog
// (IFileOpenDialog with FOS_PICKFOLDERS) on a dedicated STA thread.
func PickFolderDialog(title string) (string, error) {
	type res struct {
		path string
		err  error
	}
	ch := make(chan res, 1)

	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer func() {
			if r := recover(); r != nil {
				ch <- res{err: fmt.Errorf("folder dialog panic: %v", r)}
			}
		}()

		if err := ole.CoInitializeEx(0, ole.COINIT_APARTMENTTHREADED); err != nil {
			ch <- res{err: fmt.Errorf("CoInitializeEx(STA): %w", err)}
			return
		}
		defer ole.CoUninitialize()

		unk, err := ole.CreateInstance(clsidFileOpenDialog, iidIFileOpenDialog)
		if err != nil || unk == nil {
			ch <- res{err: fmt.Errorf("IFileOpenDialog unavailable: %v", err)}
			return
		}
		dlg := uintptr(unsafe.Pointer(unk))
		defer comRelease(dlg)

		// GetOptions (slot 10) -> SetOptions (slot 9) with FOS_PICKFOLDERS
		var opts uint32
		_, _, _ = syscall.SyscallN(comMethod(dlg, 10), dlg, uintptr(unsafe.Pointer(&opts)))
		opts |= fosPickFolders | fosForceFileSystem | fosPathMustExist
		_, _, _ = syscall.SyscallN(comMethod(dlg, 9), dlg, uintptr(opts))

		// SetTitle (slot 17)
		if title != "" {
			if tPtr, err := syscall.UTF16PtrFromString(title); err == nil {
				_, _, _ = syscall.SyscallN(comMethod(dlg, 17), dlg, uintptr(unsafe.Pointer(tPtr)))
			}
		}

		// Show (slot 3: IModalWindow::Show)
		hr, _, _ := syscall.SyscallN(comMethod(dlg, 3), dlg, 0)
		if int32(hr) < 0 {
			ch <- res{err: ErrDialogCancelled}
			return
		}

		// GetResult (slot 20: IFileDialog::GetResult -> IShellItem)
		var item uintptr
		hr, _, _ = syscall.SyscallN(comMethod(dlg, 20), dlg, uintptr(unsafe.Pointer(&item)))
		if int32(hr) < 0 || item == 0 {
			ch <- res{err: fmt.Errorf("GetResult failed: 0x%08x", uint32(hr))}
			return
		}
		defer comRelease(item)

		// IShellItem::GetDisplayName (slot 5)
		var pszName uintptr
		hr, _, _ = syscall.SyscallN(comMethod(item, 5), item, uintptr(sigdnFileSysPath), uintptr(unsafe.Pointer(&pszName)))
		if int32(hr) < 0 || pszName == 0 {
			ch <- res{err: fmt.Errorf("GetDisplayName failed: 0x%08x", uint32(hr))}
			return
		}
		defer ole.CoTaskMemFree(pszName)

		path := windowsUTF16PtrToString(pszName)
		if path == "" {
			ch <- res{err: ErrDialogCancelled}
			return
		}
		ch <- res{path: path}
	}()

	r := <-ch
	return r.path, r.err
}

func windowsUTF16PtrToString(ptr uintptr) string {
	if ptr == 0 {
		return ""
	}
	u16 := unsafe.Slice((*uint16)(unsafe.Pointer(ptr)), 32768)
	n := 0
	for n < len(u16) && u16[n] != 0 {
		n++
	}
	return syscall.UTF16ToString(u16[:n])
}
