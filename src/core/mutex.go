package main

import (
	"syscall"
	"unsafe"
)

var (
	mutexHandle syscall.Handle
	// progressMutexHandle is the cross-process named mutex guarding progress
	// dialogs (see acquireProgressMutex). Kept as a package var so release runs.
	progressMutexHandle syscall.Handle

	user32                  = syscall.NewLazyDLL("user32.dll")
	kernel32                = syscall.NewLazyDLL("kernel32.dll")
	procCreateMutexW        = kernel32.NewProc("CreateMutexW")
	procReleaseMutex        = kernel32.NewProc("ReleaseMutex")
	procCloseHandle         = kernel32.NewProc("CloseHandle")
	procWaitForSingleObject = kernel32.NewProc("WaitForSingleObject")
	procFindWindowW         = user32.NewProc("FindWindowW")
	procPostMessageW        = user32.NewProc("PostMessageW")
	procRegisterClassExW    = user32.NewProc("RegisterClassExW")
	procCreateWindowExW     = user32.NewProc("CreateWindowExW")
	procDefWindowProcW      = user32.NewProc("DefWindowProcW")
	procGetMessageW         = user32.NewProc("GetMessageW")
	procTranslateMessage    = user32.NewProc("TranslateMessage")
	procDispatchMessageW    = user32.NewProc("DispatchMessageW")
	procLoadIconW           = user32.NewProc("LoadIconW")
	procPostQuitMessage     = user32.NewProc("PostQuitMessage")
	procMessageBoxW         = user32.NewProc("MessageBoxW")

	ERROR_ALREADY_EXISTS = uintptr(183)
)

const (
	HWND_MESSAGE    = ^uintptr(3) // -4, message-only window parent
	IDI_APPLICATION = 32512
	WM_DESTROY      = 0x0002
	WM_SHOWTRAY     = 0x8001 // Custom window message to restore tray
)

// acquireMutex creates a global named mutex to prevent multiple tray instances.
// Returns true if this is the first instance.
//
// CRITICAL: We must use the error code returned by Call() directly, NOT
// a separate GetLastError() call. Between CreateMutexW returning and a
// subsequent GetLastError(), the Go runtime may run GC, scheduler ticks,
// or other goroutines — any of which can call Windows APIs and clobber
// the thread's LastError value, making single-instance detection fail.
func acquireMutex() bool {
	namePtr, _ := syscall.UTF16PtrFromString(TrayMutexName())
	ret, _, lastErr := procCreateMutexW.Call(
		0, // lpMutexAttributes = NULL
		1, // bInitialOwner = TRUE
		uintptr(unsafe.Pointer(namePtr)),
	)
	if ret == 0 {
		return false
	}
	mutexHandle = syscall.Handle(ret)
	// lastErr is the thread's LastError captured IMMEDIATELY after
	// CreateMutexW returns, before any Go code could clobber it.
	return lastErr != syscall.Errno(ERROR_ALREADY_EXISTS)
}

// releaseMutex releases the global mutex
func releaseMutex() {
	if mutexHandle != 0 {
		procReleaseMutex.Call(uintptr(mutexHandle))
		procCloseHandle.Call(uintptr(mutexHandle))
		mutexHandle = 0
	}
}

// progressMutexName returns the name of the CROSS-PROCESS mutex that guards the
// service-operation progress dialog. It is deliberately distinct from the
// single-instance tray mutex. It lives in the session namespace (NO "Global\"
// prefix) so BOTH the non-admin tray process AND its elevated action
// subprocesses — which run in the same user session — can access the same
// kernel object:
//   - elevated subprocesses each call acquireProgressMutex() when opening a
//     progress window, so a second subprocess is refused (no duplicate windows).
//   - the non-admin tray calls acquireProgressMutex() in selfElevate BEFORE
//     spawning a subprocess, so it refuses to re-prompt UAC while an operation
//     is already in flight.
// A per-process Go sync.Mutex cannot serialize the subprocesses, and "Global\"
// would be unreadable to the non-admin tray, so the session-scoped name is the
// correct choice here.
func progressMutexName() string {
	return ServiceName() + "ProgressMutex"
}

// acquireProgressMutex tries to take the cross-process progress mutex.
// It returns true if THIS caller is the first owner (i.e. no other process has
// a progress dialog open), false if another process already holds it (ERROR_
// ALREADY_EXISTS) — the caller must then refuse to open a second window.
//
// Must read the error code returned by Call() immediately (same caveat as
// acquireMutex: a later GetLastError() may be clobbered by the Go runtime).
func acquireProgressMutex() bool {
	namePtr, _ := syscall.UTF16PtrFromString(progressMutexName())
	ret, _, lastErr := procCreateMutexW.Call(
		0, // lpMutexAttributes = NULL
		1, // bInitialOwner = TRUE
		uintptr(unsafe.Pointer(namePtr)),
	)
	if ret == 0 {
		return false
	}
	h := syscall.Handle(ret)
	// If the mutex already existed, bInitialOwner=TRUE does NOT grant ownership
	// to this thread — a handle to the existing mutex is returned but we must
	// NOT hold it. Close it and report "not acquired".
	if lastErr == syscall.Errno(ERROR_ALREADY_EXISTS) {
		procCloseHandle.Call(uintptr(h))
		return false
	}
	// Newly created and owned by us.
	progressMutexHandle = h
	return true
}

// releaseProgressMutex releases the cross-process progress mutex so the next
// elevated subprocess can open its own progress dialog.
func releaseProgressMutex() {
	if progressMutexHandle != 0 {
		procReleaseMutex.Call(uintptr(progressMutexHandle))
		procCloseHandle.Call(uintptr(progressMutexHandle))
		progressMutexHandle = 0
	}
}

// isProgressMutexInUse reports whether another process currently holds the
// cross-process progress mutex (i.e. a service operation is in flight). Unlike
// acquireProgressMutex it never stores the package-level handle, so it is safe
// to call from a non-owner context such as updateMenuState or selfElevate. It
// opens the mutex, probes ownership with WaitForSingleObject(0), and closes its
// local handle.
//
// NOTE: probing by ERROR_ALREADY_EXISTS is WRONG — that code only means the
// object already exists, which stays true even after an operation releases the
// mutex (the object persists until its last handle is closed). Ownership must be
// tested with WaitForSingleObject: WAIT_OBJECT_0 => free (we acquired it, then
// release+close), WAIT_TIMEOUT => held by another process => in use.
func isProgressMutexInUse() bool {
	namePtr, _ := syscall.UTF16PtrFromString(progressMutexName())
	ret, _, _ := procCreateMutexW.Call(
		0, // lpMutexAttributes = NULL
		0, // bInitialOwner = FALSE — we only probe, never keep ownership
		uintptr(unsafe.Pointer(namePtr)),
	)
	if ret == 0 {
		return false
	}
	h := syscall.Handle(ret)
	defer procCloseHandle.Call(uintptr(h))
	r, _, _ := procWaitForSingleObject.Call(uintptr(h), 0)
	if r == 0 { // WAIT_OBJECT_0: mutex free, we acquired it — release to give back
		procReleaseMutex.Call(uintptr(h))
		return false
	}
	// WAIT_TIMEOUT (0x102): still owned by another process => in use.
	return true
}

// trayClassName returns the hidden message-window class name derived from the app.
func trayClassName() string {
	return "Chamiko" + ServiceName() + "TrayClass"
}

// trayWindowName returns the hidden message-window name derived from the app.
func trayWindowName() string {
	return "Chamiko" + ServiceName() + "Tray"
}

// restoreExistingTray finds the existing tray instance's hidden window
// and posts WM_SHOWTRAY to make it show the tray icon again
func restoreExistingTray() {
	classNamePtr, _ := syscall.UTF16PtrFromString(trayClassName())
	windowNamePtr, _ := syscall.UTF16PtrFromString(trayWindowName())

	hwnd, _, _ := procFindWindowW.Call(
		uintptr(unsafe.Pointer(classNamePtr)),
		uintptr(unsafe.Pointer(windowNamePtr)),
	)
	if hwnd != 0 {
		procPostMessageW.Call(
			hwnd,
			uintptr(WM_SHOWTRAY),
			0,
			0,
		)
	}
}

// createMessageWindow creates a hidden message-only window for receiving
// the WM_SHOWTRAY message from other instances.
// It runs the message pump in a separate goroutine.
func createMessageWindow() {
	go func() {
		instance, _, _ := kernel32.NewProc("GetModuleHandleW").Call(0)

		var wc WNDCLASSEXW
		wc.Size = uint32(unsafe.Sizeof(wc))
		wc.Style = 0
		wc.WndProc = syscall.NewCallback(windowProc)
		wc.Instance = syscall.Handle(instance)
		icon, _, _ := procLoadIconW.Call(0, uintptr(IDI_APPLICATION))
		wc.Icon = syscall.Handle(icon)

		classNamePtr, _ := syscall.UTF16PtrFromString(trayClassName())
		wc.ClassName = classNamePtr

		procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

		windowNamePtr, _ := syscall.UTF16PtrFromString(trayWindowName())
		hwnd, _, _ := procCreateWindowExW.Call(
			0,                                      // dwExStyle
			uintptr(unsafe.Pointer(classNamePtr)),  // lpClassName
			uintptr(unsafe.Pointer(windowNamePtr)), // lpWindowName
			0,                                      // dwStyle
			0, 0, 0, 0,                             // x, y, width, height
			uintptr(HWND_MESSAGE), // hWndParent = HWND_MESSAGE
			0,                     // hMenu
			uintptr(instance),     // hInstance
			0,                     // lpParam
		)

		// Message pump
		var msg MSG
		for {
			ret, _, _ := procGetMessageW.Call(
				uintptr(unsafe.Pointer(&msg)),
				0, // hWnd = NULL (all messages)
				0, // wMsgFilterMin
				0, // wMsgFilterMax
			)
			if ret == 0 || ret == ^uintptr(0) {
				break
			}
			procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
			procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
		}
		// Prevent unused variable warning
		_ = hwnd
	}()
}

// WNDCLASSEXW struct for RegisterClassExW
type WNDCLASSEXW struct {
	Size       uint32
	Style      uint32
	WndProc    uintptr
	ClsExtra   int32
	WndExtra   int32
	Instance   syscall.Handle
	Icon       syscall.Handle
	Cursor     syscall.Handle
	Background syscall.Handle
	MenuName   *uint16
	ClassName  *uint16
	IconSm     syscall.Handle
}

// MSG struct for GetMessageW
type MSG struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      struct{ X, Y int32 }
}

// windowProc handles window messages for the hidden message window
func windowProc(hwnd uintptr, msg uint32, wParam uintptr, lParam uintptr) uintptr {
	if msg == WM_SHOWTRAY {
		// Received restore request from another instance
		// Since the tray was hidden (systray.Quit() called),
		// the original process exited. The new instance will
		// handle tray display in main(). Just acknowledge.
		return 0
	}
	if msg == WM_DESTROY {
		procPostQuitMessage.Call(0)
		return 0
	}
	ret, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return ret
}
