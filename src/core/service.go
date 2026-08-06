package main

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// ============================================================
//  SCM-based service management (replaces all bat scripts)
// ============================================================

// ── Service query helpers ──
// These use read-only SCM access so they work WITHOUT admin rights
// (unlike mgr.Connect() which uses SC_MANAGER_ALL_ACCESS).

// isServiceInstalled checks if the Windows service exists via SCM.
// Uses SC_MANAGER_ENUMERATE_SERVICE (not ALL_ACCESS) — no admin needed.
func isServiceInstalled() bool {
	scm, err := windows.OpenSCManager(
		nil, nil,
		windows.SC_MANAGER_ENUMERATE_SERVICE,
	)
	if err != nil {
		return false
	}
	defer windows.CloseServiceHandle(scm)

	svc, err := windows.OpenService(
		scm,
		windows.StringToUTF16Ptr(ServiceName()),
		windows.SERVICE_QUERY_CONFIG,
	)
	if err != nil {
		return false
	}
	windows.CloseServiceHandle(svc)
	return true
}

// isServiceRunning checks if the web service is actually responding via HTTP.
func isServiceRunning() bool {
	client := &http.Client{Timeout: 1500 * time.Millisecond}
	resp, err := client.Get(AppURL())
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode < 500
}

// isAutoStart checks if the service is set to auto-start via SCM.
// Uses read-only access — no admin needed.
func isAutoStart() bool {
	scm, err := windows.OpenSCManager(
		nil, nil,
		windows.SC_MANAGER_ENUMERATE_SERVICE,
	)
	if err != nil {
		return false
	}
	defer windows.CloseServiceHandle(scm)

	svc, err := windows.OpenService(
		scm,
		windows.StringToUTF16Ptr(ServiceName()),
		windows.SERVICE_QUERY_CONFIG,
	)
	if err != nil {
		return false
	}
	defer windows.CloseServiceHandle(svc)

	// QueryServiceConfig 需要两段式：第一次只问 buffer 大小（QUERY_SERVICE_CONFIG
	// struct 后面还跟着 BinaryPathName/ServiceStartName 等内联字符串，大小远超
	// struct 本体），用 unsafe.Sizeof(cfg) 直接查会因 buffer 不足返回
	// ERROR_INSUFFICIENT_BUFFER，导致本函数永远返回 false——菜单开机自启就
	// 永远显示[关]（即便服务已是 Automatic）。
	var bytesNeeded uint32
	_ = windows.QueryServiceConfig(svc, nil, 0, &bytesNeeded)
	if bytesNeeded == 0 {
		return false
	}

	buf := make([]byte, bytesNeeded)
	var bytesNeeded2 uint32
	err = windows.QueryServiceConfig(svc, (*windows.QUERY_SERVICE_CONFIG)(unsafe.Pointer(&buf[0])), uint32(len(buf)), &bytesNeeded2)
	if err != nil {
		return false
	}

	cfg := (*windows.QUERY_SERVICE_CONFIG)(unsafe.Pointer(&buf[0]))
	return cfg.StartType == windows.SERVICE_AUTO_START
}

// getServiceBinaryPath reads the BinaryPathName of the registered service from SCM.
// Returns "" if the service is not installed or the query fails.
// Uses read-only SCM access — no admin needed. The BinaryPathName string is
// located after the QUERY_SERVICE_CONFIG struct in the returned buffer, so we
// query twice: first for the required buffer size, then for the full data.
func getServiceBinaryPath() string {
	scm, err := windows.OpenSCManager(
		nil, nil,
		windows.SC_MANAGER_ENUMERATE_SERVICE,
	)
	if err != nil {
		return ""
	}
	defer windows.CloseServiceHandle(scm)

	svc, err := windows.OpenService(
		scm,
		windows.StringToUTF16Ptr(ServiceName()),
		windows.SERVICE_QUERY_CONFIG,
	)
	if err != nil {
		return ""
	}
	defer windows.CloseServiceHandle(svc)

	var bytesNeeded uint32
	// First call with a zero-length buffer just asks for the required size.
	_ = windows.QueryServiceConfig(svc, nil, 0, &bytesNeeded)
	if bytesNeeded == 0 {
		return ""
	}

	buf := make([]byte, bytesNeeded)
	var bytesNeeded2 uint32
	err = windows.QueryServiceConfig(svc, (*windows.QUERY_SERVICE_CONFIG)(unsafe.Pointer(&buf[0])), uint32(len(buf)), &bytesNeeded2)
	if err != nil {
		return ""
	}

	cfg := (*windows.QUERY_SERVICE_CONFIG)(unsafe.Pointer(&buf[0]))
	if cfg.BinaryPathName == nil {
		return ""
	}
	return windows.UTF16PtrToString(cfg.BinaryPathName)
}

// isServiceHealthy reports whether the registered service is "healthy":
// its registered executable path exists on disk AND matches the current
// deployment location (same dir as the tray exe → data\serviceExeName).
// A service is considered broken if it's missing, its exe file is gone, its
// registered path points elsewhere (e.g. an old deploy path), or its
// ProgramData runtime files (service xml / config.json) are missing — the
// latter forces a repair so that seedRuntimeConfig() reseeds config.json and
// writeWinswXML() regenerates the xml. Without this check, "user deleted
// config.json but service is already installed" would leave the tray opening
// to a missing config with no way to recover (the install path is skipped).
// Uses read-only SCM access — no admin needed. Comparison is case-insensitive.
func isServiceHealthy() bool {
	if !isServiceInstalled() {
		return false
	}
	registered := getServiceBinaryPath()
	if registered == "" {
		return false
	}
	expected := currentConfig.ServiceExePath(getBaseDir())
	// The registered BinaryPathName may contain the exe path AND extra arguments
	// (e.g. the service xml path: "C:\...\TestQWQApp.exe" "C:\...\TestQWQApp.xml").
	// Only the FIRST executable path matters for health comparison; everything
	// after it (space-separated arguments) must be ignored, otherwise the
	// comparison is never equal and the service is wrongly treated as unhealthy
	// (triggering a pointless repair/reinstall on every startup).
	registered = extractServiceExePath(registered)
	expected = strings.Trim(expected, `"`)
	if !strings.EqualFold(filepath.Clean(registered), filepath.Clean(expected)) {
		return false
	}
	// Even if the path matches, the exe must actually exist on disk.
	_, err := os.Stat(registered)
	if err != nil {
		return false
	}
	// Also require the ProgramData service xml to exist. The xml is the runtime
	// config the service engine (WinSW) needs on install/start. If it is missing
	// (e.g. ProgramData was cleaned, or install never completed), the service
	// would be treated as "healthy" yet fail to start with a WinSW .NET exception
	// (.d.MoveNext()). Marking it unhealthy forces a repair reinstall that
	// regenerates ProgramData config.json + service xml.
	if _, statErr := os.Stat(getServiceXmlPath()); statErr != nil {
		return false
	}
	// Also require the ProgramData config.json to exist. config.json is the
	// receiver-editable authoritative config; if the receiver (or a stray
	// cleanup) removed it, the tray's "Open Config File" menu shows an error
	// and the receiver has no documented way to restore it. Marking the service
	// unhealthy here triggers the install/repair path, which calls
	// seedRuntimeConfig() to recreate config.json from app.dat factory defaults
	// (only port + log; the rest are read from app.dat at runtime anyway).
	// Note: this is read from ProgramData; if ACL blocks access it counts as
	// missing, which is the right behavior (user can't open it either).
	if _, statErr := os.Stat(getRuntimeConfigPath()); statErr != nil {
		return false
	}
	return true
}

// extractServiceExePath extracts the first quoted (or space-delimited) token from
// a service BinaryPathName, which may be something like:
//
//	"C:\dir with space\app.exe" "C:\ProgramData\...\app.xml"
//	C:\dir\app.exe "arg"  (unquoted first path is also possible)
//
// It returns just the executable path (unquoted). The exe is the first token;
// quote rules: if the string starts with a quote, take up to the closing quote;
// otherwise take up to the first space.
func extractServiceExePath(binaryPath string) string {
	s := strings.TrimSpace(binaryPath)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, `"`) {
		// Find the closing quote of the first quoted segment.
		if end := strings.Index(s[1:], `"`); end >= 0 {
			return s[1 : 1+end]
		}
		// No closing quote found; treat the whole string as the path.
		return strings.Trim(s, `"`)
	}
	// Unquoted: take everything up to the first whitespace.
	if idx := strings.IndexAny(s, " \t"); idx >= 0 {
		return s[:idx]
	}
	return s
}

// forceDeleteService removes the same-name service directly from SCM.
// Unlike invoking the registered exe's "uninstall", this works even when the
// registered exe path is missing or points to an old deployment (broken or
// leftover service). Missing service is not an error.
func forceDeleteService() error {
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("连接服务管理器失败: %v", err)
	}
	defer m.Disconnect()

	s, err := m.OpenService(ServiceName())
	if err != nil {
		// Service doesn't exist — nothing to delete.
		return nil
	}
	defer s.Close()

	// Try to stop it first (ignore errors — it may not be running).
	s.Control(svc.Stop)
	time.Sleep(500 * time.Millisecond)

	if err := s.Delete(); err != nil {
		return fmt.Errorf("删除服务 %s 失败: %v", ServiceName(), err)
	}
	return nil
}

// ============================================================
//  Service operations (install / uninstall / start / stop / toggle auto)
// ============================================================

// installService installs the Windows service.
// Always spawns a sub-process to show the walk progress dialog,
// because walk and systray cannot coexist in the same process
// (both have their own Windows message loops).
func installService() {
	if !isAdmin() {
		selfElevate("install")
		return
	}
	// 已是管理员：直接在当前进程执行（spawnAction 的子进程不会继承管理员令牌）
	handleElevatedAction("install")
}

// repairService re-installs the service from scratch, force-cleaning any
// leftover/broken same-name service first. Used to auto-recover when the
// registered service points to a missing or outdated exe path.
func repairService() {
	if !isAdmin() {
		selfElevate("repair")
		return
	}
	// 已是管理员：直接在当前进程执行
	handleElevatedAction("repair")
}

// doInstallService performs the actual service installation steps.
// The progress bar glides smoothly between milestones (smoothStep) so it never
// just jumps from one percent to the next; the real blocking work runs right
// after the bar settles onto each milestone.
func doInstallService(update func(int, string)) error {
	baseDir := getBaseDir()
	cfg := currentConfig

	// Step 1: Seed ProgramData config.json from the app.dat factory defaults
	// (only when absent — never overwrite receiver edits), then create the log
	// directory if configured. 数据目录由被托管的 app 自己实现，Cradle 不再创建/授权。
	// config.json 是接收方可编辑的权威配置，放在 ProgramData；程序目录（Program Files）保持只读。
	smoothStep(update, 0, 10, "正在初始化配置...")
	if err := seedRuntimeConfig(); err != nil {
		return err
	}
	if cfg.LogPath != "" {
		smoothStep(update, 10, 15, "正在创建日志目录...")
		if err := os.MkdirAll(cfg.LogPath, 0755); err != nil {
			return fmt.Errorf("创建日志目录失败 %s: %v", cfg.LogPath, err)
		}
	}

	// Step 2: Force-clean any existing same-name service (40%)
	// We delete directly via SCM (mgr.Delete) instead of relying on the
	// registered exe's "uninstall" — the registered exe may point to a
	// now-missing or old-deploy path (broken/leftover service), in which
	// case invoking it would fail. Direct SCM delete always works.
	smoothStep(update, 15, 40, "正在清理现有服务...")
	if err := forceDeleteService(); err != nil {
		return fmt.Errorf("清理现有服务失败: %v", err)
	}

	// Step 4: Generate the WinSW xml config into ProgramData (65%)
	// The xml is generated here (not at packaging time) because the receiver may
	// edit config.json to change service-level params; the merged config must be
	// reflected. We write only to ProgramData (C:\ProgramData\CradleApps\<appName>\service),
	// never to the program install directory (C:\Program Files stays read-only).
	// Generation runs inside the elevated install action, where writing ProgramData is fine.
	smoothStep(update, 40, 65, "正在生成服务配置...")
	xmlPath := getServiceXmlPath()
	if err := os.MkdirAll(filepath.Dir(xmlPath), 0755); err != nil {
		return fmt.Errorf("创建服务配置目录失败 %s: %v", filepath.Dir(xmlPath), err)
	}
	if err := writeWinswXML(cfg, xmlPath, baseDir); err != nil {
		return fmt.Errorf("生成服务配置失败: %v", err)
	}

	// Step 5: Install via WinSW (75%)
	smoothStep(update, 65, 75, "正在注册 Windows 服务...")

	appExePath := cfg.ServiceExePath(baseDir)
	cmd := exec.Command(appExePath, "install", xmlPath)
	cmd.Dir = filepath.Join(baseDir, dataDirName)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("服务安装失败: %v\n%s", err, string(output))
	}

	// Step 6: settle at 90% (finish). The win32 layer runs the visible
	// "90 → 100" decelerating finish animation after fn returns, so we leave
	// the last 10% for it — landing on 100 here would snap the bar full.
	smoothStep(update, 75, 90, "服务安装完成")
	update(90, "服务安装完成")
	return nil
}

// writeWinswXML writes the service config XML from the merged config.
// The service engine (WinSW) locates its config by the path passed on the command
// line (e.g. "<serviceExeName>.exe install <xmlPath>"), so the xml is written to the
// per-app ProgramData service dir and does NOT have to sit next to the exe.
//
// IMPORTANT: the xml lives OUTSIDE the program install dir (in ProgramData), so
// WinSW's %BASE% (which resolves to the XML's directory, NOT the exe directory)
// must NOT be used for web paths. Instead, every path below is emitted as an
// ABSOLUTE path derived from baseDir (the tray exe's directory, i.e. dist/).
// This keeps the service working regardless of where the xml is stored.
func writeWinswXML(cfg *Config, xmlPath, baseDir string) error {
	// Absolute paths into the program install dir (dist/):
	//   dataDir   = <baseDir>\data      (node.exe + service engine + modules)
	//   nodeExe   = <baseDir>\data\node.exe
	//   webDir    = <baseDir>\data\web  (entire Next.js standalone)
	//   serverJs  = <baseDir>\data\web\server.js (standalone web entry)
	dataDir := filepath.Join(baseDir, dataDirName)
	webDir := filepath.Join(dataDir, webDirName)
	nodeExe := filepath.Join(dataDir, "node.exe")
	serverJs := filepath.Join(webDir, "server.js")

	// Only emit <logpath> when explicitly configured; otherwise WinSW uses the
	// working directory's logs/. Cradle defaults cfg.LogPath to ProgramData\logs.
	logPathLine := ""
	if cfg.LogPath != "" {
		logPathLine = "  <logpath>" + cfg.LogPath + `</logpath>
`
	}
	logElement := "<log mode=\"" + cfg.Log.Mode + "\">"
	if cfg.Log.Mode != "none" {
		logElement += `
    <sizeThreshold>` + itoa(cfg.Log.SizeThreshold) + `</sizeThreshold>
    <keepFiles>` + itoa(cfg.Log.KeepFiles) + `</keepFiles>
`
	}
	logElement += "  </log>"

	xmlContent := `<?xml version="1.0" encoding="UTF-8"?>
<service>
  <id>` + cfg.ServiceID + `</id>
  <name>` + cfg.ServiceName + `</name>
  <description>` + cfg.ServiceDescription + ` (Port ` + itoa(cfg.Port) + `)</description>

  <executable>` + nodeExe + `</executable>
  <arguments>` + serverJs + `</arguments>
  <workingdirectory>` + webDir + `</workingdirectory>

  <startmode>Automatic</startmode>
  <delayedAutoStart>true</delayedAutoStart>
  <stoptimeout>15 sec</stoptimeout>

  <onfailure action="restart" delay="10 sec"/>
  <onfailure action="restart" delay="30 sec"/>
  <onfailure action="restart" delay="60 sec"/>
  <!-- Stop after 3 failed restart attempts (WinSW repeats the LAST action on
       further failures, so a trailing "none" prevents infinite restart/log spam). -->
  <onfailure action="none"/>
  <resetfailure>1 hour</resetfailure>

  ` + logElement + `
` + logPathLine + `
  <env name="PORT" value="` + itoa(cfg.Port) + `"/>
  <env name="HOSTNAME" value="0.0.0.0"/>
  <env name="NODE_ENV" value="production"/>
  <env name="NODE_PATH" value="` + filepath.Join(dataDir, "modules") + `"/>
</service>
`
	return os.WriteFile(xmlPath, []byte(xmlContent), 0644)
}

// itoa converts an int to a string.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// startService starts the Windows service.
func startService() {
	if !isServiceInstalled() {
		return
	}
	if !isAdmin() {
		selfElevate("start")
		return
	}
	// 已是管理员：直接在当前进程执行
	handleElevatedAction("start")
}

// doStartService starts the service via WinSW, then waits for HTTP to respond.
// The wait loop uses an ease-out curve: the bar advances quickly at first, then
// decelerates as it approaches readiness, so the user sees a lively bar that
// "almost gets there" while the real service boot completes.
func doStartService(update func(int, string)) error {
	baseDir := getBaseDir()
	appExePath := currentConfig.ServiceExePath(baseDir)

	// 每次启动服务前，用当前生效配置（已 merge ProgramData 的 config.json）重新生成
	// service.xml。因为端口/日志是通过 xml 里的 <env PORT>/<log> 传给 node 服务的，
	// 而 xml 只在安装/修复时生成。若接收方改了 config.json 的 port/log，这里会刷新
	// xml，使新配置在本次启动即生效（启动动作本就提权，能写 ProgramData 的 service 目录）。
	if err := os.MkdirAll(filepath.Dir(getServiceXmlPath()), 0755); err != nil {
		return fmt.Errorf("创建服务配置目录失败 %s: %v", filepath.Dir(getServiceXmlPath()), err)
	}
	if err := writeWinswXML(currentConfig, getServiceXmlPath(), baseDir); err != nil {
		return fmt.Errorf("刷新服务配置失败: %v", err)
	}

	// One continuous decelerating curve from 0 all the way to 28 ("near done"
	// feel), NOT two joined segments (0→20 then a fresh asymptotic 20→28) —
	// joining curves re-starts the deceleration and makes the bar linger on 27.
	smoothStep(update, 0, 28, "正在启动服务...")

	cmd := exec.Command(appExePath, "start", getServiceXmlPath())
	cmd.Dir = filepath.Join(baseDir, dataDirName)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	output, err := cmd.CombinedOutput()
	if err != nil && !strings.Contains(string(output), "already running") && !strings.Contains(string(output), "already started") {
		return fmt.Errorf("启动服务失败: %v\n%s", err, string(output))
	}

	// Ease-out wait: 30 polls × 500ms = up to 15s. Starts at 28 (already eased
	// in from 0) and eases toward 88. When the service is ready we GLIDE from
	// the current value up to 90 (never a sudden jump), then let the win32
	// finish animation play the visible 90 → 100 deceleration.
	last := 0
	for i := 0; i < 30; i++ {
		t := float64(i+1) / float64(30)
		pct := 28 + int(60*t*t) // ease-out: 28 → ~88, decelerating
		if pct > 88 {
			pct = 88
		}
		last = pct
		update(pct, "正在等待服务就绪...")
		if isServiceRunning() {
			// Ready: glide quickly from the current percent to 90 so the finish
			// is smooth but not a long stall.
			if last < 90 {
				smoothStepFast(update, last, 90, "服务已启动")
			}
			update(90, "服务已启动")
			return nil
		}
		time.Sleep(500 * time.Millisecond)
	}

	update(90, "服务已启动")
	return nil
}

// stopService stops the Windows service.
func stopService() {
	if !isAdmin() {
		selfElevate("stop")
		return
	}
	// 已是管理员：直接在当前进程执行
	handleElevatedAction("stop")
}

// doStopService stops the service via WinSW, then waits for HTTP to become unreachable.
// Same ease-out wait curve as doStartService so the bar glides, not jumps.
func doStopService(update func(int, string)) error {
	baseDir := getBaseDir()
	appExePath := currentConfig.ServiceExePath(baseDir)

	// One continuous decelerating curve from 0 → 28 (not two joined segments).
	smoothStep(update, 0, 28, "正在停止服务...")

	cmd := exec.Command(appExePath, "stop", getServiceXmlPath())
	cmd.Dir = filepath.Join(baseDir, dataDirName)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	output, err := cmd.CombinedOutput()
	if err != nil && !strings.Contains(string(output), "not started") && !strings.Contains(string(output), "not running") {
		return fmt.Errorf("停止服务失败: %v\n%s", err, string(output))
	}

	for i := 0; i < 30; i++ {
		t := float64(i+1) / float64(30)
		pct := 28 + int(60*t*t) // ease-out: 28 → ~88, decelerating
		if pct > 88 {
			pct = 88
		}
		last := pct
		update(pct, "正在等待服务停止...")
		if !isServiceRunning() {
			if last < 90 {
				smoothStepFast(update, last, 90, "服务已停止")
			}
			update(90, "服务已停止")
			return nil
		}
		time.Sleep(500 * time.Millisecond)
	}

	update(90, "服务已停止")
	return nil
}

// doShutdown 执行托盘"退出"动作：只停止服务（若运行），并**保留开机自启设置**
// （服务 StartType 保持 Automatic、托盘 Run 键不动）——这样下次开机服务/托盘仍会
// 自动启动，用户只是本次退出托盘。在提权子进程内一次完成，只弹一次 UAC。
// 进度条单调递增：停止服务段映射到 0-90，留 90-100 给 win32 完成动画。
func doShutdown(update func(int, string)) error {
	if isServiceRunning() {
		if err := doStopService(mapPct(update, 0, 90)); err != nil {
			return err
		}
	} else {
		// 服务本就没在运行：没有真实工作要做，用快档快速滑到 90（不留 slow ramp），
		// 让退出干脆，不让人等进度条慢慢爬。
		smoothStepFast(update, 0, 90, "服务未在运行")
	}

	update(90, "已退出")
	return nil
}

// toggleAutoStart toggles the service auto-start configuration.
func toggleAutoStart() {
	if !isAdmin() {
		selfElevate("toggle-auto")
		return
	}
	// 已是管理员：直接在当前进程执行
	handleElevatedAction("toggle-auto")
}

// doToggleAutoStart toggles the auto-start config via SCM.
// IMPORTANT: must read the FULL config first, modify only StartType,
// then write back the complete config. Passing a partial mgr.Config
// (e.g. only StartType) zeros out required fields like BinaryPathName,
// causing "The parameter is incorrect" from ChangeServiceConfig.
func doToggleAutoStart(update func(int, string)) error {
	smoothStep(update, 0, 30, "正在读取服务配置...")
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("连接服务管理器失败: %v", err)
	}
	defer m.Disconnect()

	s, err := m.OpenService(ServiceName())
	if err != nil {
		return fmt.Errorf("打开服务失败: %v", err)
	}
	defer s.Close()

	cfg, err := s.Config()
	if err != nil {
		return fmt.Errorf("读取服务配置失败: %v", err)
	}

	// 计算切换后的目标状态：automatic <-> manual (demand start)
	turnOn := cfg.StartType != mgr.StartAutomatic

	// Toggle: automatic <-> manual (demand start)
	if turnOn {
		cfg.StartType = mgr.StartAutomatic
	} else {
		cfg.StartType = mgr.StartManual
	}

	smoothStep(update, 30, 70, "正在更新服务配置...")
	// Pass the FULL config object — all fields preserved, only StartType changed
	err = s.UpdateConfig(cfg)
	if err != nil {
		return fmt.Errorf("更新服务配置失败: %v", err)
	}

	// 开机自启是"服务 Automatic + 托盘 Run 注册"的整体开关：
	// 开启时同时注册托盘开机自启，关闭时注销，保持一致。
	if turnOn {
		smoothStep(update, 70, 85, "正在设置开机自启...")
		if err := registerTrayAutoStart(); err != nil {
			return err
		}
	} else {
		smoothStep(update, 70, 85, "正在取消开机自启...")
		if err := unregisterTrayAutoStart(); err != nil {
			return err
		}
	}

	smoothStep(update, 85, 90, "设置完成")
	update(90, "设置完成")
	return nil
}

// uninstallService removes the Windows service.
func uninstallService() {
	if !isAdmin() {
		selfElevate("uninstall")
		return
	}
	// 已是管理员：直接在当前进程执行
	handleElevatedAction("uninstall")
}

// doUninstallService stops and deletes the service
func doUninstallService(update func(int, string)) error {
	baseDir := getBaseDir()

	smoothStep(update, 0, 20, "正在停止服务...")
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("连接服务管理器失败: %v", err)
	}

	s, err := m.OpenService(ServiceName())
	if err != nil {
		m.Disconnect()
		return fmt.Errorf("服务未安装: %v", err)
	}

	s.Control(svc.Stop)
	// During the wait for the service to wind down, keep the bar gliding up to
	// the next milestone instead of freezing for the full 2s.
	smoothStep(update, 20, 60, "正在停止服务...")
	time.Sleep(2 * time.Second)

	s.Close()
	m.Disconnect()

	appExePath := currentConfig.ServiceExePath(baseDir)
	cmd := exec.Command(appExePath, "uninstall", getServiceXmlPath())
	cmd.Dir = filepath.Join(baseDir, dataDirName)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("卸载失败: %v\n%s", err, string(output))
	}

	smoothStep(update, 60, 90, "服务已卸载")
	update(90, "服务已卸载")
	return nil
}

// ============================================================
//  Admin elevation helpers
// ============================================================

// isAdmin checks if the current process has administrator privileges
func isAdmin() bool {
	var sid *windows.SID
	err := windows.AllocateAndInitializeSid(
		&windows.SECURITY_NT_AUTHORITY,
		2,
		windows.SECURITY_BUILTIN_DOMAIN_RID,
		windows.DOMAIN_ALIAS_RID_ADMINS,
		0, 0, 0, 0, 0, 0,
		&sid,
	)
	if err != nil {
		return false
	}
	defer windows.FreeSid(sid)

	token := windows.GetCurrentProcessToken()
	isMember, err := token.IsMember(sid)
	if err != nil {
		return false
	}
	return isMember
}

// selfElevate restarts the current executable with admin privileges and the given action.
// It returns true if the elevated action was actually launched (or is running
// in-process), false if it was refused because another service operation is
// already in flight — callers MUST NOT treat a refused action as completed.
func selfElevate(action string) bool {
	// If a service operation is already in flight (another elevated subprocess
	// holds the cross-process progress mutex), refuse to spawn a new one — this
	// avoids prompting UAC again for a click that would just be dropped by the
	// mutex in showWin32ProgressDialog. The probe only reads ownership and does
	// not itself hold the mutex, so it is safe to call from this non-owner tray.
	if isProgressMutexInUse() {
		return false
	}

	exePath, err := os.Executable()
	if err != nil {
		fmt.Printf("Failed to get executable path: %v\n", err)
		return false
	}

	verb, _ := windows.UTF16PtrFromString("runas")
	filePtr, _ := windows.UTF16PtrFromString(exePath)
	argsPtr, _ := windows.UTF16PtrFromString("--action=" + action)

	windows.ShellExecute(0, verb, filePtr, argsPtr, nil, 1)
	return true
}

// ============================================================
//  Command-line action handling (called by elevated process)
// ============================================================

// mapPct returns a wrapper around an update callback that re-maps the source
// progress percent (0-100) onto the closed interval [min,max]. This lets several
// sequential stages (install then start) share ONE continuous progress bar that
// never resets back to 0 — each stage advances the bar monotonically.
func mapPct(update func(int, string), min, max int) func(int, string) {
	return func(srcPct int, msg string) {
		if srcPct < 0 {
			srcPct = 0
		}
		if srcPct > 100 {
			srcPct = 100
		}
		dst := min + (max-min)*srcPct/100
		if dst < min {
			dst = min
		}
		if dst > max {
			dst = max
		}
		update(dst, msg)
	}
}

// smoothStep glides the progress bar from `from` toward `to` with a HARD speed
// cap and an ease-in curve (fast at first, decelerating as it approaches `to`),
// so it visibly "settles" onto each stage milestone instead of rushing through
// it. maxPctPerFrame caps how many percent can advance per frame and
// smoothFrameMs sets the frame time, together forcing a minimum animation
// duration no matter how large the stage gap is — the bar can never zip to the
// next stage faster than the eye can follow. `to` is then reported exactly.
func smoothStep(update func(int, string), from, to int, msg string) {
	if to <= from {
		return
	}
	// Number of frames = gap / maxPctPerFrame, so a large gap takes proportionally
	// many frames (each capped), keeping total time ≥ gap*frameMs/maxPctPerFrame.
	frames := (to - from + maxPctPerFrame - 1) / maxPctPerFrame
	if frames < 1 {
		frames = 1
	}
	cur := from
	total := float64(to - from)
	for i := 1; i <= frames; i++ {
		// ease-in: 1-(1-t)² → moves quickly at first, decelerates near `to`,
		// giving a smooth "landing" on the stage instead of a crash into it.
		t := float64(i) / float64(frames)
		target := from + int(total*(1-(1-t)*(1-t)))
		if target > to {
			target = to
		}
		// Hard speed cap: never advance more than maxPctPerFrame in one frame.
		if target-cur > maxPctPerFrame {
			target = cur + maxPctPerFrame
		}
		if target <= cur {
			target = cur + 1
		}
		if target > to {
			target = to
		}
		cur = target
		update(cur, msg)
		time.Sleep(smoothFrameMs)
	}
	update(to, msg)
}

// smoothStepFast is a snappier version of smoothStep for the "work already done,
// just glide up to 90 before the finish animation" stage. The main multi-stage
// progress (install etc.) uses the slow smoothStep so each phase is visible, but
// a fast service start/stop that becomes ready immediately shouldn't drag a long
// slow ramp — it just eases up to the finish point quickly.
func smoothStepFast(update func(int, string), from, to int, msg string) {
	if to <= from {
		return
	}
	frames := (to - from + fastPctPerFrame - 1) / fastPctPerFrame
	if frames < 1 {
		frames = 1
	}
	cur := from
	total := float64(to - from)
	for i := 1; i <= frames; i++ {
		t := float64(i) / float64(frames)
		target := from + int(total*(1-(1-t)*(1-t))) // ease-in: decelerate near to
		if target > to {
			target = to
		}
		if target-cur > fastPctPerFrame {
			target = cur + fastPctPerFrame
		}
		if target <= cur {
			target = cur + 1
		}
		if target > to {
			target = to
		}
		cur = target
		update(cur, msg)
		time.Sleep(fastFrameMs)
	}
	update(to, msg)
}

// Smoothing speed limits (shared across all progress animations).
const (
	// smoothFrameMs is the time per animation frame.
	smoothFrameMs = 50 * time.Millisecond
	// maxPctPerFrame caps how many percent the bar may advance per frame, so no
	// matter how large a stage gap is (or how fast the real work completes) the
	// bar always has a visible, followable animation.
	maxPctPerFrame = 1

	// Fast-finish ramp tuning: used by smoothStepFast for the "just wrap up to
	// 90" stage after a service is already started/stopped. Faster than the
	// multi-stage ramp so a fast operation doesn't feel like it stalls.
	fastFrameMs   = 30 * time.Millisecond
	fastPctPerFrame = 4
)

// handleElevatedAction executes the requested action in an elevated context.
// Called from main() when --action flag is detected.
func handleElevatedAction(action string) {
	switch action {
	case "install":
		// 安装(0-65) + 启动(65-100) 合并到一个连续的进度条，不出现"两次 100%"。
		// stage=true：多阶段，心跳跟随真实阶段锚点，保留各阶段数值感。
		showWin32ProgressDialog("服务安装", true, func(update func(int, string)) error {
			if err := doInstallService(mapPct(update, 0, 65)); err != nil {
				return err
			}
			time.Sleep(300 * time.Millisecond)
			return doStartService(mapPct(update, 65, 100))
		})

	case "repair":
		// Repair = force-clean leftover/broken service, then reinstall.
		// doInstallService already force-deletes via SCM, so a broken
		// service registered with a dead exe path is handled cleanly.
		// 安装(0-65) + 启动(65-100) 合并到一个连续的进度条。
		showWin32ProgressDialog("服务修复重装", true, func(update func(int, string)) error {
			if err := doInstallService(mapPct(update, 0, 65)); err != nil {
				return err
			}
			time.Sleep(300 * time.Millisecond)
			return doStartService(mapPct(update, 65, 100))
		})

	case "toggle-auto":
		showWin32ProgressDialog("开机自启设置", false, func(update func(int, string)) error {
			return doToggleAutoStart(update)
		})

	case "uninstall":
		showWin32ProgressDialog("服务卸载", false, func(update func(int, string)) error {
			return doUninstallService(update)
		})

	case "start":
		showWin32ProgressDialog("启动服务", false, func(update func(int, string)) error {
			return doStartService(update)
		})

	case "stop":
		showWin32ProgressDialog("停止服务", false, func(update func(int, string)) error {
			return doStopService(update)
		})

	case "shutdown":
		showWin32ProgressDialog("退出", false, func(update func(int, string)) error {
			return doShutdown(update)
		})
	}
}
