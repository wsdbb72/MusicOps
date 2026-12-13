//go:build windows

package desktop

import (
	_ "embed"
	"encoding/binary"
	"fmt"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	wmSetIcon          = 0x0080
	iconSmall          = 0
	iconBig            = 1
	iconSmall2         = 2
	imageIcon          = 1
	smCXIcon           = 11
	smCYIcon           = 12
	smCXSmIcon         = 49
	smCYSmIcon         = 50
	lrDefaultColor     = 0x00000000
	lrShared           = 0x00008000
	idiApplicationIcon = 32512
	iconResourceVer    = 0x00030000
	gclpHIcon          = -14
	gclpHIconSm        = -34
	swRestore          = 9
	swpNoSize          = 0x0001
	swpNoMove          = 0x0002
	swpNoZOrder        = 0x0004
	swpNoActivate      = 0x0010
	swpFrameChanged    = 0x0020
)

//go:embed assets/musicops.ico
var windowIconICO []byte

var (
	windowIconUser32              = windows.NewLazySystemDLL("user32.dll")
	windowIconKernel32            = windows.NewLazySystemDLL("kernel32.dll")
	windowIconShell32             = windows.NewLazySystemDLL("shell32.dll")
	procWindowIconSendMessageW    = windowIconUser32.NewProc("SendMessageW")
	procWindowIconGetClassNameW   = windowIconUser32.NewProc("GetClassNameW")
	procWindowIconLoadImageW      = windowIconUser32.NewProc("LoadImageW")
	procWindowIconGetMetric       = windowIconUser32.NewProc("GetSystemMetrics")
	procWindowIconGetDpiForWindow = windowIconUser32.NewProc("GetDpiForWindow")
	procWindowIconSetClassLongPtr = windowIconUser32.NewProc("SetClassLongPtrW")
	procWindowIconSetWindowPos    = windowIconUser32.NewProc("SetWindowPos")
	procWindowIconShowWindow      = windowIconUser32.NewProc("ShowWindow")
	procWindowIconBringToTop      = windowIconUser32.NewProc("BringWindowToTop")
	procWindowIconSetForeground   = windowIconUser32.NewProc("SetForegroundWindow")
	procWindowIconGetModule       = windowIconKernel32.NewProc("GetModuleHandleW")
	procWindowIconCreateIcon      = windowIconUser32.NewProc("CreateIconFromResourceEx")
	procSetAppUserModelID         = windowIconShell32.NewProc("SetCurrentProcessExplicitAppUserModelID")
)

var (
	cachedIconMu      sync.Mutex
	cachedIconCache   = map[int]uintptr{}
	appIDOnce         sync.Once
	enumWindowsMu     sync.Mutex
	enumWindowsOnce   sync.Once
	enumWindowsCB     uintptr
	enumWindowsPID    uint32
	enumWindowsResult []windows.HWND
)

func enumWailsWindowsProc(hwnd uintptr, _ uintptr) uintptr {
	var ownerID uint32
	if _, err := windows.GetWindowThreadProcessId(windows.HWND(hwnd), &ownerID); err == nil &&
		ownerID == enumWindowsPID && isWailsWindow(windows.HWND(hwnd)) {
		enumWindowsResult = append(enumWindowsResult, windows.HWND(hwnd))
	}
	return 1
}

func ensureWindowsAppUserModelID() {
	appIDOnce.Do(func() {
		if procSetAppUserModelID.Find() != nil {
			return
		}
		if id, err := windows.UTF16PtrFromString("MusicOps.Desktop"); err == nil {
			procSetAppUserModelID.Call(uintptr(unsafe.Pointer(id)))
		}
	})
}

func findWailsWindows() ([]windows.HWND, error) {
	enumWindowsOnce.Do(func() {
		enumWindowsCB = windows.NewCallback(enumWailsWindowsProc)
	})
	enumWindowsMu.Lock()
	defer enumWindowsMu.Unlock()
	enumWindowsPID = windows.GetCurrentProcessId()
	enumWindowsResult = make([]windows.HWND, 0, 2)
	if err := windows.EnumWindows(enumWindowsCB, nil); err != nil {
		enumWindowsResult = nil
		return nil, fmt.Errorf("enumerate MusicOps windows: %w", err)
	}
	handles := enumWindowsResult
	enumWindowsResult = nil
	return handles, nil
}

// bringNativeWindowToFront restores and activates the Wails top-level window
// so clicking the tray icon or launching a second instance always brings the
// app to the foreground.
func bringNativeWindowToFront() {
	handles, err := findWailsWindows()
	if err != nil {
		return
	}
	for _, hwnd := range handles {
		procWindowIconShowWindow.Call(uintptr(hwnd), swRestore)
		procWindowIconBringToTop.Call(uintptr(hwnd))
		procWindowIconSetForeground.Call(uintptr(hwnd))
	}
}

func iconPixelSizesForWindow(hwnd windows.HWND) (smallSize, bigSize int) {
	if procWindowIconGetDpiForWindow.Find() == nil {
		if dpi, _, _ := procWindowIconGetDpiForWindow.Call(uintptr(hwnd)); dpi >= 96 && dpi <= 480 {
			smallSize = int((16*dpi + 48) / 96)
			bigSize = int((32*dpi + 48) / 96)
			if smallSize < 16 {
				smallSize = 16
			}
			if bigSize < 32 {
				bigSize = 32
			}
			return smallSize, bigSize
		}
	}
	return metric(procWindowIconGetMetric, smCXSmIcon), metric(procWindowIconGetMetric, smCXIcon)
}

// applyNativeWindowIcon pins the packaged multi-resolution DIB brand icon to
// every top-level Wails window and its window class (GCLP_HICON / GCLP_HICONSM
// + WM_SETICON), using the window's exact DPI so neither the title-bar corner
// icon nor the taskbar button drifts or blurs.
func applyNativeWindowIcon() error {
	ensureWindowsAppUserModelID()
	handles, err := findWailsWindows()
	if err != nil {
		return err
	}
	if len(handles) == 0 {
		return fmt.Errorf("MusicOps Wails window is not ready")
	}

	module, _, _ := procWindowIconGetModule.Call(0)
	for _, hwnd := range handles {
		smallSize, bigSize := iconPixelSizesForWindow(hwnd)
		small, err := loadWindowIcon(module, smallSize, smallSize)
		if err != nil {
			return err
		}
		large, err := loadWindowIcon(module, bigSize, bigSize)
		if err != nil {
			return err
		}
		if procWindowIconSetClassLongPtr.Find() == nil {
			idxBig := gclpHIcon
			idxSmall := gclpHIconSm
			procWindowIconSetClassLongPtr.Call(uintptr(hwnd), uintptr(idxBig), large)
			procWindowIconSetClassLongPtr.Call(uintptr(hwnd), uintptr(idxSmall), small)
		}
		procWindowIconSendMessageW.Call(uintptr(hwnd), wmSetIcon, iconSmall, small)
		procWindowIconSendMessageW.Call(uintptr(hwnd), wmSetIcon, iconSmall2, small)
		procWindowIconSendMessageW.Call(uintptr(hwnd), wmSetIcon, iconBig, large)
		procWindowIconSetWindowPos.Call(uintptr(hwnd), 0, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoZOrder|swpNoActivate|swpFrameChanged)
	}
	return nil
}

func isWailsWindow(hwnd windows.HWND) bool {
	var class [128]uint16
	length, _, _ := procWindowIconGetClassNameW.Call(
		uintptr(hwnd),
		uintptr(unsafe.Pointer(&class[0])),
		uintptr(len(class)),
	)
	if length == 0 || length >= uintptr(len(class)) {
		return false
	}
	return windows.UTF16ToString(class[:int(length)]) == "wailsWindow"
}

func loadWindowIcon(module uintptr, width, height int) (uintptr, error) {
	cachedIconMu.Lock()
	if cached, ok := cachedIconCache[width]; ok && cached != 0 {
		cachedIconMu.Unlock()
		return cached, nil
	}
	cachedIconMu.Unlock()
	// Prefer the embedded multi-resolution DIB ICO first so exact DPI sizes
	// (16/20/24/32/40/48/64) render pixel-sharp without Win32 scaling drift.
	if icon, err := loadEmbeddedWindowIcon(width, height); err == nil && icon != 0 {
		cachedIconMu.Lock()
		cachedIconCache[width] = icon
		cachedIconMu.Unlock()
		return icon, nil
	}
	if module != 0 {
		icon, _, _ := procWindowIconLoadImageW.Call(
			module,
			uintptr(idiApplicationIcon),
			imageIcon,
			uintptr(width),
			uintptr(height),
			lrDefaultColor|lrShared,
		)
		if icon != 0 {
			cachedIconMu.Lock()
			cachedIconCache[width] = icon
			cachedIconMu.Unlock()
			return icon, nil
		}
	}
	return loadEmbeddedWindowIcon(width, height)
}

func loadEmbeddedWindowIcon(width, height int) (uintptr, error) {
	bits, err := embeddedIconBits(windowIconICO, width)
	if err != nil {
		return 0, err
	}
	icon, _, callErr := procWindowIconCreateIcon.Call(
		uintptr(unsafe.Pointer(&bits[0])),
		uintptr(len(bits)),
		1, // fIcon
		iconResourceVer,
		uintptr(width),
		uintptr(height),
		lrDefaultColor,
	)
	if icon == 0 {
		return 0, fmt.Errorf("create embedded MusicOps window icon: %v", callErr)
	}
	return icon, nil
}

// embeddedIconBits selects the exact or smallest ICO frame that covers the
// requested pixel size, falling back to the largest frame.
func embeddedIconBits(ico []byte, target int) ([]byte, error) {
	if len(ico) < 6 || binary.LittleEndian.Uint16(ico[0:2]) != 0 || binary.LittleEndian.Uint16(ico[2:4]) != 1 {
		return nil, fmt.Errorf("embedded MusicOps icon is not a valid ICO file")
	}
	count := int(binary.LittleEndian.Uint16(ico[4:6]))
	if count < 1 || len(ico) < 6+16*count {
		return nil, fmt.Errorf("embedded MusicOps icon has no image frames")
	}
	bestSize := -1
	bestOffset := uint32(0)
	bestLength := uint32(0)
	for index := 0; index < count; index++ {
		entry := ico[6+16*index : 6+16*(index+1)]
		size := int(entry[0])
		if size == 0 {
			size = 256
		}
		length := binary.LittleEndian.Uint32(entry[8:12])
		offset := binary.LittleEndian.Uint32(entry[12:16])
		if length == 0 || uint64(offset)+uint64(length) > uint64(len(ico)) {
			continue
		}
		if bestSize < 0 ||
			(size >= target && (bestSize < target || size < bestSize)) ||
			(bestSize < target && size > bestSize) {
			bestSize = size
			bestOffset = offset
			bestLength = length
		}
	}
	if bestSize < 0 {
		return nil, fmt.Errorf("embedded MusicOps icon has no readable image frame")
	}
	return ico[int(bestOffset):int(bestOffset+bestLength)], nil
}

func metric(proc *windows.LazyProc, index int) int {
	value, _, _ := proc.Call(uintptr(index))
	if value == 0 {
		switch index {
		case smCXSmIcon, smCYSmIcon:
			return 16
		default:
			return 32
		}
	}
	return int(value)
}
