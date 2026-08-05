package main

import (
	"fmt"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

// ── Win32 constants ──
const (
	win32CS_VREDRAW    = 0x0001
	win32CS_HREDRAW    = 0x0002
	win32WS_POPUP      = 0x80000000
	win32WS_VISIBLE    = 0x10000000
	win32WS_EX_TOPMOST = 0x00000008
	WM_CREATE          = 0x0001
	WM_PAINT           = 0x000F
	WM_ERASEBKGND     = 0x0014
	WM_CLOSE           = 0x0010
	// WM_DESTROY = 0x0002 already defined in mutex.go

	WM_USER_CUSTOM     = 0x0400
	WM_UPDATE_PROG     = WM_USER_CUSTOM + 1
	WM_CLOSE_DLG       = WM_USER_CUSTOM + 2

	SM_CXSCREEN     = 0
	SM_CYSCREEN     = 1
	DT_LEFT         = 0x00000000
	DT_CENTER       = 0x00000001
	DT_VCENTER      = 0x00000004
	DT_SINGLELINE   = 0x00000020
	TRANSPARENT     = 1
	CLEARTYPE_QUALITY = 4
	DEFAULT_CHARSET = 1
	FW_BOLD         = 700
)

// ── Additional proc declarations (extending mutex.go's user32/kernel32) ──
var (
	gdi32 = syscall.NewLazyDLL("gdi32.dll")

	procGetDC              = user32.NewProc("GetDC")
	procReleaseDC          = user32.NewProc("ReleaseDC")
	procBeginPaint         = user32.NewProc("BeginPaint")
	procEndPaint           = user32.NewProc("EndPaint")
	procGetClientRect     = user32.NewProc("GetClientRect")
	procSetWindowLongPtrW = user32.NewProc("SetWindowLongPtrW")
	procGetWindowLongPtrW = user32.NewProc("GetWindowLongPtrW")
	procGetSystemMetrics  = user32.NewProc("GetSystemMetrics")
	procDestroyWindow     = user32.NewProc("DestroyWindow")
	procLoadCursorW       = user32.NewProc("LoadCursorW")
	procFillRect          = user32.NewProc("FillRect")
	procDrawTextW         = user32.NewProc("DrawTextW")
	procInvalidateRect    = user32.NewProc("InvalidateRect")
	procSetWindowPos      = user32.NewProc("SetWindowPos")

	procSetBkMode          = gdi32.NewProc("SetBkMode")
	procCreateSolidBrush   = gdi32.NewProc("CreateSolidBrush")
	procDeleteObject       = gdi32.NewProc("DeleteObject")
	procCreateFontIndirectW = gdi32.NewProc("CreateFontIndirectW")
	procSelectObject       = gdi32.NewProc("SelectObject")
	procSetTextColor       = gdi32.NewProc("SetTextColor")
	procRoundRect          = gdi32.NewProc("RoundRect")
	procFrameRect          = user32.NewProc("FrameRect")
	procCreateRoundRectRgn = gdi32.NewProc("CreateRoundRectRgn")
	procSetWindowRgn       = user32.NewProc("SetWindowRgn")
)

// ── Extended Win32 structs ──
type WIN32RECT struct{ Left, Top, Right, Bottom int32 }
type WIN32PAINTSTRUCT struct {
	HDC         uintptr
	FErase      int32
	RcPaint     WIN32RECT
	FRestore    int32
	FIncUpdate  int32
	RgbReserved [32]byte
}
type WIN32LOGFONTW struct {
	LfHeight         int32
	LfWidth          int32
	LfEscapement     int32
	LfOrientation    int32
	LfWeight         int32
	LfItalic         byte
	LfUnderline      byte
	LfStrikeOut      byte
	LfCharSet        byte
	LfOutPrecision   byte
	LfClipPrecision  byte
	LfQuality        byte
	LfPitchAndFamily byte
	LfFaceName       [32]uint16
}

// ── Progress dialog state ──
type win32ProgressState struct {
	mu      sync.Mutex
	percent int
	message string
	done    bool
	hasErr  bool
	errMsg  string
	closing bool
	title   string

	// fillAnim: when the work finishes successfully, instead of snapping to
	// 100% we keep the bar "working" (blue) and run a short accelerating
	// animation from the last real percent up to 100, then close. This gives a
	// smooth "rush to done" feel instead of a hard jump.
	fillAnim bool   // a fill-to-100 animation is currently running
	animMsg  string // message shown during the fill animation

	// heartbeat: an independent goroutine that keeps the bar easing forward
	// toward a high "almost done" percent while the real work is blocked on
	// exec/SCM calls. Real update() calls always win (never lower percent);
	// the heartbeat fills the dead time so the bar never freezes mid-stage.
	// Closed by the message-loop goroutine when the dialog is being torn down.
	heartbeatStop chan struct{}
	// stage: true for multi-stage actions (install/repair) where each stage's
	// milestone should stay visible on the bar (heartbeat only creeps a little
	// past the latest anchor). false for single-stage actions (start/stop/
	// toggle/uninstall/shutdown) where the heartbeat eases up to a high
	// "almost done" percent.
	stage bool
	// anchor: the percent of the most recent REAL update() call, used in stage
	// mode so the heartbeat stays near the current stage instead of overshooting
	// to a high percent.
	anchor int
	// fPercent: the heartbeat's float progress. It exponentially approaches the
	// heartbeat target (a high "almost done" percent, or anchor+range in stage
	// mode), never quite reaching it, so the bar eases forward while the real
	// work is blocked. After each tick the int percent is taken from fPercent
	// unless a real update() set a higher value.
	fPercent float64
}

// progressActive is true while a progress dialog is on screen (the whole
// operation + finish animation + window close window). The tray menu's
// updateMenuState() reads it to disable every action item so the user gets
// visible feedback that an operation is in progress and the second click is
// being rejected (instead of being silently swallowed by the lock above).
var progressActive atomic.Bool

// IsProgressActive reports whether a service operation's progress dialog is
// currently running. The tray menu uses this to disable action items while a
// start/stop/toggle-auto/etc. is in flight, so the user gets immediate visual
// feedback that the click was rejected (rather than wondering why nothing
// happened).
func IsProgressActive() bool {
	return progressActive.Load()
}

// showWin32ProgressDialog creates a pure Win32 progress dialog.
// Uses GetMessage (standard blocking message loop) + PostMessage for goroutine-safe UI updates.
func showWin32ProgressDialog(title string, stage bool, fn func(update func(int, string)) error) {
	// If another progress dialog is already running, refuse this request — do
	// NOT open a second window (would run two operations on the same service).
	//
	// The gate is a CROSS-PROCESS named mutex, NOT just an in-process Go mutex:
	// for a non-admin tray every action runs in a SEPARATE elevated subprocess
	// (selfElevate spawns TestQWQ.exe --action=...), and a per-process lock
	// cannot stop two such subprocesses from each opening their own progress
	// window. The Global\<ServiceID>Progress mutex is shared by all of them, so
	// the first subprocess takes it and every later one is refused.
	if !acquireProgressMutex() {
		return
	}
	progressActive.Store(true)
	// Released on every return path below via defer.
	defer func() {
		progressActive.Store(false)
		releaseProgressMutex()
	}()

	state := &win32ProgressState{
		title:         title,
		message:       "准备中...",
		heartbeatStop: make(chan struct{}),
		stage:         stage,
	}
	gProgressWinState = state

	// Register window class
	className := syscall.StringToUTF16Ptr("ChamikoProgressWindow")
	instance, _, _ := kernel32.NewProc("GetModuleHandleW").Call(0)

	wc := WNDCLASSEXW{
		Size:        uint32(unsafe.Sizeof(WNDCLASSEXW{})),
		Style:       win32CS_HREDRAW | win32CS_VREDRAW,
		WndProc:     syscall.NewCallback(progressWndProc),
		Instance:    syscall.Handle(instance),
		Cursor:     0,
		Background: 0,
		ClassName:  className,
	}
	cursor, _, _ := procLoadCursorW.Call(0, uintptr(IDI_APPLICATION))
	if cursor != 0 {
		wc.Cursor = syscall.Handle(cursor)
	}
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

	// Center on screen
	cxScreen, _, _ := procGetSystemMetrics.Call(SM_CXSCREEN)
	cyScreen, _, _ := procGetSystemMetrics.Call(SM_CYSCREEN)
	winW, winH := 420, 240
	winX := (int(cxScreen) - winW) / 2
	winY := (int(cyScreen) - winH) / 2

	titlePtr := syscall.StringToUTF16Ptr(TrayAppName() + " - " + title)

	hwnd, _, _ := procCreateWindowExW.Call(
		uintptr(win32WS_EX_TOPMOST),
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(titlePtr)),
		uintptr(win32WS_POPUP|win32WS_VISIBLE),
		uintptr(winX), uintptr(winY),
		uintptr(winW), uintptr(winH),
		0, 0,
		uintptr(instance),
		0,
	)
	gProgressHwnd = hwnd

	if hwnd == 0 {
		fmt.Println("win32Progress: CreateWindowExW failed")
		gProgressWinState = nil
		_ = fn(func(int, string) {})
		return
	}

	// Round corners
	rgn, _, _ := procCreateRoundRectRgn.Call(0, 0, uintptr(winW+1), uintptr(winH+1), 14, 14)
	procSetWindowRgn.Call(hwnd, rgn, 1)

	// ── Heartbeat: keep the bar gently moving during real (blocking) work. ──
	// The real work goroutine reports milestones via update(); between two
	// milestones the bar would otherwise freeze. This heartbeat creeps percent
	// toward an upper ceiling (92, leaving room for the finish "rush to 100")
	// on an ease-out curve, so any stage that takes a while keeps the bar alive
	// without ever faking completion. It stops when the dialog is torn down.
	go heartbeatProgress(hwnd, state)

	// Background work goroutine
	go func() {
		defer func() {
			if r := recover(); r != nil {
				state.mu.Lock()
				state.hasErr = true
				state.done = true
				state.errMsg = fmt.Sprintf("错误: %v", r)
				state.mu.Unlock()
				procPostMessageW.Call(hwnd, WM_UPDATE_PROG, 0, 0)
				time.Sleep(2 * time.Second)
				procPostMessageW.Call(hwnd, WM_CLOSE_DLG, 0, 0)
			}
		}()

		err := fn(func(percent int, msg string) {
			state.mu.Lock()
			// In stage mode, record the latest real milestone so the heartbeat
			// stays near the current stage instead of overshooting.
			if state.stage {
				state.anchor = percent
			}
			// Only accept monotonic progress. The heartbeat may have crept percent
			// ahead of a milestone the caller is about to report (e.g. while the
			// wait loop between two polls is sleeping); if the new value is lower,
			// keep the higher one so the bar never visually goes backwards.
			if percent > state.percent {
				state.percent = percent
			}
			// Keep the heartbeat's float value in sync so it eases forward from
			// the real milestone rather than lagging behind it.
			if float64(percent) > state.fPercent {
				state.fPercent = float64(percent)
			}
			state.message = msg
			state.mu.Unlock()
			procPostMessageW.Call(hwnd, WM_UPDATE_PROG, 0, 0)
		})

		if err != nil {
			// ── Failure: show the error, keep it visible, then close. ──
			state.mu.Lock()
			state.done = true
			state.hasErr = true
			state.errMsg = err.Error()
			state.mu.Unlock()
			procPostMessageW.Call(hwnd, WM_UPDATE_PROG, 0, 0)
			time.Sleep(2500 * time.Millisecond)
			procPostMessageW.Call(hwnd, WM_CLOSE_DLG, 0, 0)
			return
		}

		// ── Success: run a clear, slow "finish" animation. ──
		// The bar stays blue + "即将完成..." and glides smoothly into 100, in
		// two stages so there is never a sudden jump:
		//   1. if the current percent is below 90 (fast operation), ease up to
		//      90 over a few frames;
		//   2. then decelerate 90 → 100 so the last ~10% is clearly visible.
		// We never move backwards: if the real work already reported a higher
		// percent (e.g. install's mapPct landing ~96) we just finish from there.
		// fn has already returned, so this is a completion ceremony.
		state.mu.Lock()
		state.fillAnim = true
		state.animMsg = "即将完成..."
		cur := state.percent
		state.mu.Unlock()

		// Stage 1: ease from the current low value up to 90 (if needed).
		if cur < 90 {
			from := cur
			for i := 1; i <= 6; i++ {
				t := float64(i) / float64(6)
				cur = from + int(float64(90-from)*(t*t))
				if cur > 90 {
					cur = 90
				}
				state.mu.Lock()
				state.percent = cur
				state.mu.Unlock()
				procPostMessageW.Call(hwnd, WM_UPDATE_PROG, 0, 0)
				time.Sleep(30 * time.Millisecond)
			}
		}

		// Stage 2: decelerate 90 → 100, visibly easing off at the end.
		for cur < 100 {
			remaining := 100 - cur
			// Ease-out: step = max(1, remaining/8). As remaining shrinks the
			// step shrinks too, so the bar visibly decelerates into 100. With a
			// 40ms frame the 90→100 tail takes ~10 frames (~400ms) — clearly
			// visible, not a flash.
			step := remaining / 8
			if step < 1 {
				step = 1
			}
			cur += step
			if cur > 100 {
				cur = 100
			}
			state.mu.Lock()
			state.percent = cur
			state.mu.Unlock()
			procPostMessageW.Call(hwnd, WM_UPDATE_PROG, 0, 0)
			time.Sleep(40 * time.Millisecond)
		}

		// Reached 100%: hold on the full bar ("操作完成!") before closing.
		state.mu.Lock()
		state.done = true
		state.fillAnim = false
		state.mu.Unlock()
		procPostMessageW.Call(hwnd, WM_UPDATE_PROG, 0, 0)
		time.Sleep(1200 * time.Millisecond)
		procPostMessageW.Call(hwnd, WM_CLOSE_DLG, 0, 0)
	}()

	// ── Message loop ──
	var msg MSG
	for {
		ret, _, _ := procGetMessageW.Call(
			uintptr(unsafe.Pointer(&msg)), 0, 0, 0,
		)
		if int32(ret) == 0 || int32(ret) == -1 {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
	}

	// Stop the heartbeat before clearing the dialog state.
	close(state.heartbeatStop)

	gProgressWinState = nil
	gProgressHwnd = 0
}

// heartbeatProgress keeps the progress bar alive during real (blocking) work
// by easing it forward toward a high "almost done" percent (heartbeatTarget),
// then holding still (NO oscillation). It runs on its own goroutine, ticking
// every heartbeatTick. This reads as "the bar is nearly there" while the real
// work (exec/SCM wait) is still going, and it never jumps or wiggles. Real
// update() calls always win (never lower percent); once the bar reaches
// heartbeatTarget it simply holds until the work finishes and the finish
// animation takes over. Stops when the work is done or the finish starts.
func heartbeatProgress(hwnd uintptr, s *win32ProgressState) {
	ticker := time.NewTicker(heartbeatTick)
	defer ticker.Stop()
	for {
		select {
		case <-s.heartbeatStop:
			return
		case <-ticker.C:
			s.mu.Lock()
			if s.done || s.fillAnim {
				s.mu.Unlock()
				continue
			}
			// Choose the ease target: in stage mode (multi-stage install/repair)
			// stay near the latest real anchor so each stage's value stays
			// readable; otherwise ease up to a high "almost done" percent. Either
			// way, once reached we HOLD still — no wiggle/jump.
			var target float64
			if s.stage {
				t := float64(s.anchor + stageHeartbeatRange)
				if t > float64(heartbeatTarget) {
					t = float64(heartbeatTarget)
				}
				target = t
			} else {
				target = float64(heartbeatTarget)
			}
			s.fPercent += (target - s.fPercent) / heartbeatEase
			hb := int(s.fPercent)
			if hb > int(target) {
				hb = int(target)
			}
			if hb > s.percent {
				s.percent = hb
			}
			s.mu.Unlock()
			procPostMessageW.Call(hwnd, WM_UPDATE_PROG, 0, 0)
		}
	}
}

// ── Heartbeat tuning ──
const (
	// heartbeatTick is how often the bar creeps forward while work is blocked.
	heartbeatTick = 60 * time.Millisecond
	// heartbeatTarget is the high "almost done" percent the heartbeat eases
	// toward while real work is still blocked (single-stage actions), then holds
	// (no oscillation). It sits below the finish-tail start (90) so the finish
	// animation still has room to run. Real update() milestones override it.
	heartbeatTarget = 85
	// stageHeartbeatRange: in stage mode (multi-stage install/repair) the
	// heartbeat only creeps a little past the latest real anchor, so each
	// stage's numeric value stays readable instead of jumping to the high target.
	stageHeartbeatRange = 5
	// heartbeatEase: each tick closes ~1/heartbeatEase of the remaining gap to
	// the target, so the bar eases off smoothly. A LARGER value makes the creep
	// slower and more uniform — the bar glides up instead of rocketing to the
	// target and then lingering there. With 30, ~0→85 takes a couple seconds and
	// the real work usually finishes before the bar reaches the high percent, so
	// it rarely "sits at 84 waiting".
	heartbeatEase = 30
)

// ── Global for WndProc (only one dialog at a time) ──
var gProgressWinState *win32ProgressState
var gProgressHwnd uintptr

// ── Window Procedure ──
func progressWndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	switch msg {
	case WM_CREATE:
		// State is in the global gProgressWinState, set before CreateWindowEx
		return 0

	case WM_UPDATE_PROG:
		procInvalidateRect.Call(hwnd, 0, 1)
		return 0

	case WM_PAINT:
		if gProgressWinState != nil {
			paintProgress(hwnd, gProgressWinState)
		}
		return 0

	case WM_ERASEBKGND:
		return 1

	case WM_DESTROY:
		procPostQuitMessage.Call(0)
		return 0

	case WM_CLOSE_DLG:
		if gProgressWinState != nil {
			s := gProgressWinState
			s.mu.Lock()
			if s.done && !s.closing {
				s.closing = true
				s.mu.Unlock()
				procDestroyWindow.Call(hwnd)
			} else {
				s.mu.Unlock()
			}
		}
		return 0

	case WM_CLOSE:
		if gProgressWinState != nil {
			s := gProgressWinState
			s.mu.Lock()
			done := s.done
			s.mu.Unlock()
			if done {
				procDestroyWindow.Call(hwnd)
			}
		}
		return 0
	}

	ret, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return ret
}

// ── Custom Painting ──
func paintProgress(hwnd uintptr, s *win32ProgressState) {
	var ps WIN32PAINTSTRUCT
	hdc, _, _ := procBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
	if hdc == 0 {
		return
	}
	defer procEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))

	var rc WIN32RECT
	procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)))
	w := int(rc.Right - rc.Left)

	// ── Body background ──
	bgBrush, _, _ := procCreateSolidBrush.Call(0x00FAF7F5) // #F5F7FA
	defer procDeleteObject.Call(bgBrush)
	procSetBkMode.Call(hdc, TRANSPARENT)
	procFillRect.Call(hdc, uintptr(unsafe.Pointer(&rc)), bgBrush)

	// ── Header ──
	hdrBrush, _, _ := procCreateSolidBrush.Call(0x00E8731A) // #1A73E8
	defer procDeleteObject.Call(hdrBrush)
	hdrRect := WIN32RECT{Left: 0, Top: 0, Right: int32(w), Bottom: 56}
	procFillRect.Call(hdc, uintptr(unsafe.Pointer(&hdrRect)), hdrBrush)

	// ── Title ──
	titleFont := createSysFont("Microsoft YaHei", 22, FW_BOLD)
	defer procDeleteObject.Call(titleFont)
	oldFont, _, _ := procSelectObject.Call(hdc, titleFont)
	defer procSelectObject.Call(hdc, oldFont)
	procSetTextColor.Call(hdc, 0x00FFFFFF)
	titleRect := WIN32RECT{Left: 20, Top: 12, Right: int32(w - 20), Bottom: 44}
	tp := syscall.StringToUTF16Ptr(s.title)
	procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(tp)), ^uintptr(0),
		uintptr(unsafe.Pointer(&titleRect)),
		DT_LEFT|DT_VCENTER|DT_SINGLELINE)

	// ── Read state ──
	s.mu.Lock()
	message := s.message
	percent := s.percent
	done := s.done
	hasErr := s.hasErr
	errMsg := s.errMsg
	fillAnim := s.fillAnim
	animMsg := s.animMsg
	s.mu.Unlock()

	if message == "" {
		message = "准备中..."
	}
	if fillAnim {
		message = animMsg
	}

	// ── Status text ──
	msgFont := createSysFont("Microsoft YaHei", 20, 0)
	defer procDeleteObject.Call(msgFont)
	procSelectObject.Call(hdc, msgFont)
	procSetTextColor.Call(hdc, 0x00505050)
	msgRect := WIN32RECT{Left: 24, Top: 70, Right: int32(w - 24), Bottom: 94}
	mp := syscall.StringToUTF16Ptr(message)
	procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(mp)), ^uintptr(0),
		uintptr(unsafe.Pointer(&msgRect)),
		DT_LEFT|DT_VCENTER|DT_SINGLELINE)

	// ── Progress bar track ──
	barX, barY, barW, barH := 24, 108, w-48, 8
	trackBrush, _, _ := procCreateSolidBrush.Call(0x00E0E0E0)
	defer procDeleteObject.Call(trackBrush)
	trackRect := WIN32RECT{Left: int32(barX), Top: int32(barY), Right: int32(barX + barW), Bottom: int32(barY + barH)}
	procFillRect.Call(hdc, uintptr(unsafe.Pointer(&trackRect)), trackBrush)
	// Draw a subtle 1px border using a thin frame
	procFrameRect.Call(hdc, uintptr(unsafe.Pointer(&trackRect)), trackBrush)

	// ── Progress fill ──
	if percent > 0 {
		fillW := int(float64(barW) * float64(percent) / 100.0)
		if fillW < 2 {
			fillW = 2
		}
		if fillW > barW {
			fillW = barW
		}
		var color uintptr
		if done {
			if hasErr {
				color = 0x003543EA // red
			} else {
				color = 0x0053A834 // green
			}
		} else {
			color = 0x00F48542 // blue
		}
		fillBrush, _, _ := procCreateSolidBrush.Call(color)
		defer procDeleteObject.Call(fillBrush)
		fillRect2 := WIN32RECT{Left: int32(barX), Top: int32(barY), Right: int32(barX + fillW), Bottom: int32(barY + barH)}
		procFillRect.Call(hdc, uintptr(unsafe.Pointer(&fillRect2)), fillBrush)
		// No RoundRect here — it would draw a black outline over the fill with the
		// default pen, hiding the progress color.
	}

	// ── Percent label ──
	pctFont := createSysFont("Microsoft YaHei", 16, 0)
	defer procDeleteObject.Call(pctFont)
	procSelectObject.Call(hdc, pctFont)
	procSetTextColor.Call(hdc, 0x00969696)
	pctRect := WIN32RECT{Left: int32(barX), Top: int32(barY + barH + 4), Right: int32(barX + barW), Bottom: int32(barY + barH + 22)}
	pctStr := fmt.Sprintf("%d%%", percent)
	pp := syscall.StringToUTF16Ptr(pctStr)
	procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(pp)), ^uintptr(0),
		uintptr(unsafe.Pointer(&pctRect)),
		DT_LEFT|DT_VCENTER|DT_SINGLELINE)

	// ── Footer ──
	bottomY := barY + barH + 28
	if done {
		footerFont := createSysFont("Microsoft YaHei", 24, FW_BOLD)
		defer procDeleteObject.Call(footerFont)
		procSelectObject.Call(hdc, footerFont)
		doneColor := uintptr(0x0053A834) // green
		doneText := "操作完成!"
		if hasErr {
			doneColor = 0x003543EA // red
			doneText = errMsg
		}
		procSetTextColor.Call(hdc, doneColor)
		fr := WIN32RECT{Left: 0, Top: int32(bottomY), Right: int32(w), Bottom: int32(bottomY + 42)}
		fp := syscall.StringToUTF16Ptr(doneText)
		procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(fp)), ^uintptr(0),
			uintptr(unsafe.Pointer(&fr)),
			DT_CENTER|DT_VCENTER|DT_SINGLELINE)
	} else {
		hintFont := createSysFont("Microsoft YaHei", 18, 0)
		defer procDeleteObject.Call(hintFont)
		procSelectObject.Call(hdc, hintFont)
		procSetTextColor.Call(hdc, 0x00969696)
		hr := WIN32RECT{Left: 0, Top: int32(bottomY), Right: int32(w), Bottom: int32(bottomY + 42)}
		hintText := "请耐心等待，操作进行中..."
		if fillAnim {
			hintText = "即将完成..."
		}
		hp := syscall.StringToUTF16Ptr(hintText)
		procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(hp)), ^uintptr(0),
			uintptr(unsafe.Pointer(&hr)),
			DT_CENTER|DT_VCENTER|DT_SINGLELINE)
	}
}

func createSysFont(face string, height int32, weight int32) uintptr {
	var lf WIN32LOGFONTW
	lf.LfHeight = -height
	lf.LfWeight = weight
	lf.LfCharSet = DEFAULT_CHARSET
	lf.LfQuality = CLEARTYPE_QUALITY
	for i, c := range syscall.StringToUTF16(face) {
		if i < 32 {
			lf.LfFaceName[i] = c
		}
	}
	f, _, _ := procCreateFontIndirectW.Call(uintptr(unsafe.Pointer(&lf)))
	return f
}
