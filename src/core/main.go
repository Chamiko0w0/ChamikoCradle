package main

import (
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/getlantern/systray"
)

// ServiceName returns the configured Windows service name.
func ServiceName() string {
	if currentConfig != nil {
		return currentConfig.ServiceID
	}
	return "CradleAppService"
}

// AppURL returns the configured web app URL.
func AppURL() string {
	if currentConfig != nil {
		return currentConfig.AppURL()
	}
	return "http://localhost:3000"
}

// TrayMutexName returns the configured mutex name.
func TrayMutexName() string {
	if currentConfig != nil {
		return currentConfig.TrayMutexName()
	}
	return "Global\\CradleAppServiceTray"
}

// TrayAppName returns the configured display name.
func TrayAppName() string {
	if currentConfig != nil {
		return currentConfig.AppName
	}
	return "CradleApp"
}

// getBaseDir returns the directory containing the tray exe
func getBaseDir() string {
	exePath, err := os.Executable()
	if err != nil {
		return "."
	}
	return filepathDir(exePath)
}

func filepathDir(p string) string {
	i := len(p) - 1
	for i >= 0 && os.IsPathSeparator(p[i]) {
		i--
	}
	for i >= 0 && !os.IsPathSeparator(p[i]) {
		i--
	}
	if i < 0 {
		return "."
	}
	return p[:i]
}

func main() {
	// Parse command-line flags for elevated actions
	actionFlag := flag.String("action", "", "Elevated action: install, repair, start, stop, toggle-auto, uninstall")
	// startup 由注册表 Run 键在开机自启时传入（registerTrayAutoStart 写入），
	// 用于区分"开机自启拉起"与"用户双击启动"：自启拉起时托盘只显示图标，
	// 不主动安装/启动服务（服务由 Windows 按 Automatic 自动启动）。
	startup := flag.Bool("startup", false, "Started by the Run key at logon (tray auto-start)")
	flag.Parse()

	// Load configuration from the identity file app.dat (required for service ops)
	if _, err := loadConfig(); err != nil {
		// Show a visible error dialog (stdout/stderr are hidden in GUI mode)
		// so a missing/invalid app.dat doesn't fail silently.
		showErrorDialog(TrayAppName()+" - 启动失败", err.Error()+"\n\n请确保程序目录下存在 app.dat 配置文件。")
		os.Exit(1)
	}

	// Verify package integrity (server.js, .next/server, both exes, LICENSE, app.dat).
	// Any protected file modified/deleted → refuse to start, so tampering is caught.
	if err := verifyPackageIntegrity(); err != nil {
		showErrorDialog(TrayAppName()+" - 完整性校验失败", err.Error()+"\n\n检测到程序文件被修改或缺失，已拒绝启动。请重新解压/重新安装本应用。")
		os.Exit(1)
	}

	// If running as an elevated action handler, execute and exit
	if *actionFlag != "" {
		handleElevatedAction(*actionFlag)
		os.Exit(0)
	}

	// --- Normal tray mode ---

	// Create hidden message window FIRST (before mutex check)
	// This window receives the WM_SHOWTRAY message from other instances
	createMessageWindow()

	// Check if another tray instance is already running
	if !acquireMutex() {
		// Another instance is running, tell it to restore and exit
		restoreExistingTray()
		fmt.Println(TrayAppName() + " tray is already running, restoring existing instance.")
		return
	}
	defer releaseMutex()

	// ── 开机自启拉起（--startup）时不干预服务 ──
	// 开机自启时服务已按 Automatic 由 Windows 自动启动，托盘只负责显示图标，
	// 不主动安装/启动服务（避免多余 UAC、避免与系统服务管理冲突）。
	if !*startup {
		// 双击启动托盘：确保服务可用并运行（合并为一次 UAC）。
		// 需安装/修复 → install/repair（内部已合并"安装+启动"一个进度条）；
		// 已装但未运行 → 仅 start。两种情况都只弹一次 UAC。
		//
		// 托盘图标只有在服务启动成功后才显示：若启动失败（安装失败/服务未起/
		// 用户取消 UAC 等），直接报错退出，不留下托盘图标，也避免用户在启动
		// 过程中再次操作托盘导致冲突。
		if !ensureServiceRunning() {
			releaseMutex()
			showErrorDialog(TrayAppName()+" - 启动失败",
				"服务未能启动，请检查服务安装或稍后重试。\n\n若多次失败，请以管理员身份重新运行本程序。")
			os.Exit(1)
		}
	}

	// Start system tray (blocks until systray.Quit() is called)
	systray.Run(onReady, onExit)
}

// ensureServiceRunning 在双击启动托盘时确保服务可用并运行，全程只弹一次 UAC。
// 返回 true 表示服务已成功运行（可显示托盘）；false 表示启动失败（调用方应
// 报错退出、不显示托盘）。
//
//  1. 服务不存在或损坏（!isServiceHealthy）→ 走 install / repair。
//     install/repair 在提权子进程内已合并"安装 + 启动"（一个进度条）。
//  2. 服务已装且健康但未运行 → 仅 start。
//
// 两种情况合成一个动作提升一次，避免原先"安装后服务尚未就绪又触发第二次
// start UAC"的两次授权问题。
func ensureServiceRunning() bool {
	if !isServiceHealthy() {
		// 未安装或损坏 → 安装/修复（内部已含启动），等待就绪。
		action := "install"
		if isServiceInstalled() {
			// 已注册但损坏（缺失/旧 exe 路径）→ 自动修复重装
			action = "repair"
		}
		elevateServiceAction(action)
		return waitServiceReady()
	}

	// 服务健康且已安装：若未运行才需要启动，否则已就绪。
	if !isServiceRunning() {
		elevateServiceAction("start")
		return waitServiceReady()
	}
	return true
}

// elevateServiceAction 以管理员权限执行指定服务动作。
//
// 非管理员 → selfElevate 弹 UAC，提权子进程内执行。
// 已提权（本进程是管理员）→ 直接在当前进程执行 handleElevatedAction。
//   注意不能用 spawnAction：ShellExecute "open" 启动的子进程不会继承父进程的
//   管理员令牌（UAC split token），会以普通权限运行，导致改服务 StartType 等
//   需要管理员的 SCM 操作失败（表现为开机自启开关点了没反应、一直显示[关]）。
// 返回后调用方自行等待就绪。
//
// 返回值：true 表示该动作已真正发起（提权子进程已 spawn 或在当前进程执行）；
// false 表示因另一服务操作正在进行而被拒绝（如操作进行中点"退出"）。调用方
// 对依赖该动作结果的后续步骤（如退出托盘）必须检查返回值，绝不能把"被拒绝"
// 当成"已完成"。
func elevateServiceAction(action string) bool {
	if !isAdmin() {
		return selfElevate(action)
	}
	handleElevatedAction(action)
	return true
}

// waitServiceReady 轮询等待 web 服务 HTTP 就绪（最多约 15 秒）。
// 返回 true 表示服务已就绪，false 表示超时未就绪（启动失败）。
func waitServiceReady() bool {
	for i := 0; i < 30; i++ {
		if isServiceRunning() {
			return true
		}
		time.Sleep(500 * time.Millisecond)
	}
	return false
}

// Global menu item references for dynamic updates
var (
	mStatus  *systray.MenuItem
	mOpen    *systray.MenuItem
	mStart   *systray.MenuItem
	mStop    *systray.MenuItem
	mAuto    *systray.MenuItem
	mExit    *systray.MenuItem
	isAutoState       bool
)

func onReady() {
	systray.SetIcon(loadIcon())
	systray.SetTitle(TrayAppName())
	systray.SetTooltip(currentConfig.TrayTooltip)

	// Build menu with current state
	buildMenu()

	// Start background goroutine to periodically refresh service status
	go refreshLoop()
}

func onExit() {
	// No extra cleanup needed — mutex released by defer in main()
}

// refreshLoop periodically refreshes the menu state to reflect actual service status.
// This handles cases where the service is started/stopped externally.
func refreshLoop() {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for range ticker.C {
		updateMenuState()
	}
}

// updateMenuState updates menu items based on current service status.
func updateMenuState() {
	if mStatus == nil || mStart == nil || mStop == nil || mAuto == nil || mOpen == nil || mExit == nil {
		return
	}

	isInstalled := isServiceInstalled()
	isRunning := isServiceRunning()

	mStatus.SetTitle(formatStatus(isInstalled, isRunning))

	if isRunning {
		mOpen.Enable()
	} else {
		mOpen.Disable()
	}

	// While a service operation is in flight (either in-process via
	// IsProgressActive, or an elevated subprocess via the cross-process mutex),
	// disable every action item INCLUDING 退出. This is belt-and-suspenders on
	// top of the mExit handler's own isProgressMutexInUse() guard, so the menu
	// item is greyed out and the user can't even attempt it mid-operation.
	inOp := IsProgressActive() || isProgressMutexInUse()
	if !isInstalled || inOp {
		mStart.Disable()
		mStop.Disable()
		mAuto.Disable()
	} else {
		if isRunning {
			mStart.Disable()
			mStop.Enable()
		} else {
			mStart.Enable()
			mStop.Disable()
		}
		mAuto.Enable()
	}

	if inOp {
		mExit.Disable()
	} else {
		mExit.Enable()
	}

	isAutoState = isAutoStart()
	if isAutoState {
		mAuto.SetTitle("[开] 开机自启")
	} else {
		mAuto.SetTitle("[关] 开机自启")
	}
}

func buildMenu() {
	appName := TrayAppName()
	isRunning := isServiceRunning()
	isInstalled := isServiceInstalled()
	isAutoState = isAutoStart()

	// ── Status bar (top) ──
	statusText := formatStatus(isInstalled, isRunning)
	mStatus = systray.AddMenuItem(statusText, "")
	mStatus.Disable()
	systray.AddSeparator()

	// ── Open Web UI ──
	mOpen = systray.AddMenuItem("打开 "+appName, "在默认浏览器中打开网页")
	if !isRunning {
		mOpen.Disable()
	}
	go func() {
		for range mOpen.ClickedCh {
			openBrowser(AppURL())
		}
	}()

	systray.AddSeparator()

	// ── Start Service ──
	mStart = systray.AddMenuItem("启动服务", "启动 "+appName+" 服务")
	if isRunning || !isInstalled {
		mStart.Disable()
	}
	go func() {
		for range mStart.ClickedCh {
			startService()
			time.Sleep(1500 * time.Millisecond)
			updateMenuState()
		}
	}()

	// ── Stop Service ──
	mStop = systray.AddMenuItem("停止服务", "停止 "+appName+" 服务")
	if !isRunning || !isInstalled {
		mStop.Disable()
	}
	go func() {
		for range mStop.ClickedCh {
			stopService()
			time.Sleep(1500 * time.Millisecond)
			updateMenuState()
		}
	}()

	systray.AddSeparator()

	// ── Auto-Start Toggle ──
	autoText := "[关] 开机自启"
	if isAutoState {
		autoText = "[开] 开机自启"
	}
	mAuto = systray.AddMenuItem(autoText, "点击切换开机自动启动")
	if !isInstalled {
		mAuto.Disable()
	}
	go func() {
		for range mAuto.ClickedCh {
			newState := !isAutoState
			isAutoState = newState
			if newState {
				mAuto.SetTitle("[开] 开机自启")
			} else {
				mAuto.SetTitle("[关] 开机自启")
			}
			toggleAutoStart()
			time.Sleep(2 * time.Second)
			updateMenuState()
		}
	}()

	// ── Open App Data Dir ──
	// 打开用户可改的应用数据目录（ProgramData：config.json + logs/ + service/ xml）。
	// 直接打开目录无需提权，用户自行决定改哪个文件、是否给自己加写权限。
	mConfig := systray.AddMenuItem("打开应用数据目录", "打开可配置项 config.json 与日志所在目录（ProgramData）")
	go func() {
		for range mConfig.ClickedCh {
			if err := openAppDataDir(); err != nil {
				showErrorDialog(TrayAppName()+" - 打开应用数据目录失败", err.Error())
			}
		}
	}()

	systray.AddSeparator()

	// ── Hide Icon ──
	// 隐藏图标：只注销托盘开机自启（下次开机托盘不再自动出现），
	// 保留服务 Automatic（服务下次开机仍自动启动），且不停止当前运行的服务。
	mHide := systray.AddMenuItem("隐藏图标", "隐藏后双击 "+appName+".exe 可恢复")
	go func() {
		for range mHide.ClickedCh {
			_ = unregisterTrayAutoStart()
			releaseMutex()
			systray.Quit()
		}
	}()
	_ = mHide

	// ── Exit ──
	// 退出：若服务在运行则先提权停服务（shutdown），否则直接退出托盘（不弹 UAC）。
	// 开机自启设置保持不变（服务 StartType / 托盘 Run 键都不动，下次开机仍自启）。
	mExit = systray.AddMenuItem("退出 "+appName, "停止服务并退出 "+appName)
	go func() {
		for range mExit.ClickedCh {
			// If a service operation is in flight (an elevated subprocess holds the
			// cross-process progress mutex), do NOT quit the tray — quitting would
			// vanish the icon while the operation keeps running, with no way to
			// recover or observe it. Refuse the exit this click; user can retry after
			// the operation finishes.
			if isProgressMutexInUse() {
				continue
			}
		needShutdown := isServiceRunning()
		if needShutdown {
			// elevateServiceAction returns false only if the shutdown was
			// refused (shouldn't happen here since the mutex is free, but guard
			// defensively) — in that case do NOT quit the tray.
			if !elevateServiceAction("shutdown") {
				continue
			}
			time.Sleep(2 * time.Second)
		}
		releaseMutex()
		systray.Quit()
		}
	}()
	_ = mExit
}

// formatStatus returns a human-readable status string
func formatStatus(installed, running bool) string {
	if !installed {
		return "服务状态：未安装（请先安装服务）"
	}
	if running {
		return "服务状态：运行中"
	}
	return "服务状态：已停止"
}
