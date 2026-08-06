package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"unsafe"
)

// showErrorDialog shows a Win32 message box with an error, so GUI-mode
// failures are visible instead of silently exiting (stdout/stderr are hidden).
func showErrorDialog(title, message string) {
	titlePtr, _ := syscall.UTF16PtrFromString(title)
	msgPtr, _ := syscall.UTF16PtrFromString(message)
	// MB_ICONERROR (0x10) | MB_OK (0x0) | MB_TOPMOST (0x40000)
	procMessageBoxW.Call(0, uintptr(unsafe.Pointer(msgPtr)), uintptr(unsafe.Pointer(titlePtr)), 0x40010)
}

// openBrowser opens the given URL in the default browser
func openBrowser(url string) {
	cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	_ = cmd.Start()
}

// openAppDataDir opens the receiver-editable ProgramData dir (config.json / logs /
// service xml) in Explorer. Unlike directly opening the config file, opening a
// directory needs NO elevation — the user decides which file to edit and whether
// to grant themselves write permission. Returns an error if the dir is missing.
func openAppDataDir() error {
	dir := getAppDataDir()
	if _, err := os.Stat(dir); err != nil {
		return fmt.Errorf("应用数据目录 %s 不存在。\n请先安装/启动服务，首次运行会自动生成该目录。", dir)
	}
	// explorer.exe 直接打开目录；普通权限即可，无需提权。
	cmd := exec.Command("explorer.exe", dir)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return cmd.Start()
}

// loadIcon 返回托盘图标字节。
// 优先读 data/modules/@chamiko/runtime/icon.ico（与完整性清单同藏在"伪装依赖"中，
// 不在 dist 根暴露图标文件；换图标只需替换该文件，无需重编译托盘 exe）；
// 找不到则返回 nil（systray 会显示系统默认图标）。
func loadIcon() []byte {
	ext := filepath.Join(getBaseDir(), dataDirName, "modules", "@chamiko", "runtime", "icon.ico")
	if data, err := os.ReadFile(ext); err == nil {
		return data
	}
	return nil
}
