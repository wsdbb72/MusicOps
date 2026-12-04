//go:build windows

package desktop

import (
	"log"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	wmUser             = 0x0400
	wmTrayCallback     = wmUser + 42
	wmCommand          = 0x0111
	wmClose            = 0x0010
	wmDestroy          = 0x0002
	wmLButtonUp        = 0x0202
	wmLButtonDblClk    = 0x0203
	wmRButtonUp        = 0x0205
	wmContextMenu      = 0x007B
	nimAdd             = 0x00000000
	nimDelete          = 0x00000002
	nifMessage         = 0x00000001
	nifIcon            = 0x00000002
	nifTip             = 0x00000004
	mfString           = 0x00000000
	mfSeparator        = 0x00000800
	tpmRightButton     = 0x0002
	tpmBottomAlign     = 0x0020
	tpmNonotify        = 0x0080
	tpmReturnCmd       = 0x0100
	trayCmdShow        = 1001
	trayCmdOpenBrowser = 1002
	trayCmdCheckUpdate = 1003
	trayCmdQuit        = 1004
)

var (
	trayShell32                 = windows.NewLazySystemDLL("shell32.dll")
	procShellNotifyIconW        = trayShell32.NewProc("Shell_NotifyIconW")
	procRegisterClassExW        = windowIconUser32.NewProc("RegisterClassExW")
	procCreateWindowExW         = windowIconUser32.NewProc("CreateWindowExW")
	procDefWindowProcW          = windowIconUser32.NewProc("DefWindowProcW")
	procDestroyWindow           = windowIconUser32.NewProc("DestroyWindow")
	procGetMessageW             = windowIconUser32.NewProc("GetMessageW")
	procTranslateMessage        = windowIconUser32.NewProc("TranslateMessage")
	procDispatchMessageW        = windowIconUser32.NewProc("DispatchMessageW")
	procPostMessageW            = windowIconUser32.NewProc("PostMessageW")
	procPostQuitMessage         = windowIconUser32.NewProc("PostQuitMessage")
	procCreatePopupMenu         = windowIconUser32.NewProc("CreatePopupMenu")
	procAppendMenuW             = windowIconUser32.NewProc("AppendMenuW")
	procTrackPopupMenu          = windowIconUser32.NewProc("TrackPopupMenu")
	procDestroyMenu             = windowIconUser32.NewProc("DestroyMenu")
	procGetCursorPos            = windowIconUser32.NewProc("GetCursorPos")
	procDestroyIcon             = windowIconUser32.NewProc("DestroyIcon")
	procRegisterWindowMessageW  = windowIconUser32.NewProc("RegisterWindowMessageW")
)

type wndClassExW struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     uintptr
	hIcon         uintptr
	hCursor       uintptr
	hbrBackground uintptr
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       uintptr
}

type pointWin struct {
	x int32
	y int32
}

type msgWin struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      pointWin
}

type notifyIconDataW struct {
	cbSize           uint32
	hWnd             uintptr
	uID              uint32
	uFlags           uint32
	uCallbackMessage uint32
	hIcon            uintptr
	szTip            [128]uint16
	dwState          uint32
	dwStateMask      uint32
	szInfo           [256]uint16
	uVersion         uint32
	szInfoTitle      [64]uint16
	dwInfoFlags      uint32
	guidItem         windows.GUID
	hBalloonIcon     uintptr
}

var (
	trayMu      sync.Mutex
	trayActive  *nativeTray
)

type nativeTray struct {
	hwnd           uintptr
	hIcon          uintptr
	actions        TrayActions
	taskbarCreated uint32
}

// startNativeTray installs a real Windows notification-area (system tray) icon
// using Shell_NotifyIconW so the user always has a visible status-bar icon to
// restore the MusicOps window, open the WebUI in a browser, check updates, or quit.
func startNativeTray(actions TrayActions, logger *log.Logger) func() {
	ready := make(chan uintptr, 1)
	done := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(done)

		module, _, _ := procWindowIconGetModule.Call(0)
		className, _ := syscall.UTF16PtrFromString("MusicOpsTrayWindow")
		tbcName, _ := syscall.UTF16PtrFromString("TaskbarCreated")
		tbcMsg, _, _ := procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(tbcName)))

		tray := &nativeTray{
			actions:        actions,
			taskbarCreated: uint32(tbcMsg),
		}
		trayMu.Lock()
		trayActive = tray
		trayMu.Unlock()

		wc := wndClassExW{
			cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			lpfnWndProc:   windows.NewCallback(trayWndProc),
			hInstance:     module,
			lpszClassName: className,
		}
		procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

		title, _ := syscall.UTF16PtrFromString("MusicOps Tray")
		hwnd, _, _ := procCreateWindowExW.Call(
			0,
			uintptr(unsafe.Pointer(className)),
			uintptr(unsafe.Pointer(title)),
			0, 0, 0, 0, 0, 0, 0, module, 0,
		)
		if hwnd == 0 {
			if logger != nil {
				logger.Printf("windows tray window creation failed")
			}
			ready <- 0
			return
		}
		tray.hwnd = hwnd

		smSize := metric(procWindowIconGetMetric, smCXSmIcon)
		icon, err := loadWindowIcon(module, smSize, smSize)
		if err != nil {
			if logger != nil {
				logger.Printf("windows tray icon load failed: %v", err)
			}
		} else {
			tray.hIcon = icon
		}
		tray.addIcon()
		ready <- hwnd

		var msg msgWin
		for {
			ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
			if int32(ret) <= 0 {
				break
			}
			procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
			procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
		}

		tray.removeIcon()
		if tray.hIcon != 0 {
			procDestroyIcon.Call(tray.hIcon)
		}
		trayMu.Lock()
		if trayActive == tray {
			trayActive = nil
		}
		trayMu.Unlock()
	}()

	hwnd := <-ready
	var once sync.Once
	return func() {
		once.Do(func() {
			if hwnd != 0 {
				procPostMessageW.Call(hwnd, wmClose, 0, 0)
				<-done
			}
		})
	}
}

func (t *nativeTray) nid() notifyIconDataW {
	var data notifyIconDataW
	data.cbSize = uint32(unsafe.Sizeof(data))
	data.hWnd = t.hwnd
	data.uID = 1
	data.uFlags = nifMessage | nifIcon | nifTip
	data.uCallbackMessage = wmTrayCallback
	data.hIcon = t.hIcon
	tip, _ := syscall.UTF16FromString("MusicOps")
	copy(data.szTip[:], tip)
	return data
}

func (t *nativeTray) addIcon() {
	data := t.nid()
	procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&data)))
}

func (t *nativeTray) removeIcon() {
	data := t.nid()
	procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&data)))
}

func (t *nativeTray) showContextMenu() {
	hMenu, _, _ := procCreatePopupMenu.Call()
	if hMenu == 0 {
		return
	}
	defer procDestroyMenu.Call(hMenu)

	addItem := func(flags uintptr, id uintptr, label string) {
		var ptr uintptr
		if label != "" {
			u, _ := syscall.UTF16PtrFromString(label)
			ptr = uintptr(unsafe.Pointer(u))
		}
		procAppendMenuW.Call(hMenu, flags, id, ptr)
	}
	addItem(mfString, trayCmdShow, "显示 MusicOps 窗口")
	addItem(mfString, trayCmdOpenBrowser, "在浏览器中打开")
	addItem(mfString, trayCmdCheckUpdate, "检查更新")
	addItem(mfSeparator, 0, "")
	addItem(mfString, trayCmdQuit, "退出 MusicOps")

	var pt pointWin
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	procWindowIconSetForeground.Call(t.hwnd)
	cmd, _, _ := procTrackPopupMenu.Call(
		hMenu,
		tpmRightButton|tpmBottomAlign|tpmNonotify|tpmReturnCmd,
		uintptr(pt.x),
		uintptr(pt.y),
		0,
		t.hwnd,
		0,
	)
	// Win32 KB135788: post WM_NULL after TrackPopupMenu so clicking outside the
	// menu always dismisses it reliably on subsequent invocations.
	procPostMessageW.Call(t.hwnd, 0, 0, 0)
	switch cmd {
	case trayCmdShow:
		if t.actions.Show != nil {
			go t.actions.Show()
		}
	case trayCmdOpenBrowser:
		if t.actions.OpenInBrowser != nil {
			go t.actions.OpenInBrowser()
		}
	case trayCmdCheckUpdate:
		if t.actions.CheckUpdates != nil {
			go t.actions.CheckUpdates()
		}
	case trayCmdQuit:
		if t.actions.Quit != nil {
			go t.actions.Quit()
		}
	}
}

func trayWndProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	trayMu.Lock()
	tray := trayActive
	trayMu.Unlock()

	if tray != nil && tray.taskbarCreated != 0 && uint32(msg) == tray.taskbarCreated {
		tray.addIcon()
		return 0
	}
	switch msg {
	case wmTrayCallback:
		if tray != nil {
			switch lParam {
			case wmLButtonUp, wmLButtonDblClk:
				if tray.actions.Show != nil {
					go tray.actions.Show()
				}
			case wmRButtonUp, wmContextMenu:
				tray.showContextMenu()
			}
		}
		return 0
	case wmClose:
		procDestroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		procPostQuitMessage.Call(0)
		return 0
	default:
		ret, _, _ := procDefWindowProcW.Call(hwnd, msg, wParam, lParam)
		return ret
	}
}
