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

// openConfigFile opens the receiver-editable config.json (ProgramData) with the
// system default editor. Returns an error (with a clear message) if the file is
// missing, so the tray can show a dialog instead of failing silently.
func openConfigFile() error {
	path := getRuntimeConfigPath()
	if _, err := os.Stat(path); err != nil {
		return fmt.Errorf("配置文件 %s 不存在。\n请先安装/启动服务，首次运行会自动生成该配置文件。", path)
	}
	// rundll32 url.dll,FileProtocolHandler 会调用系统默认程序（如记事本/VS Code）打开文件。
	cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", path)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return cmd.Start()
}

// loadIcon 返回托盘图标字节。
// 优先读 exe 旁边的外部 icon.ico（换图标只需替换该文件，无需重编译托盘 exe）；
// 找不到则返回 nil（systray 会显示系统默认图标）。
func loadIcon() []byte {
	ext := filepath.Join(getBaseDir(), "icon.ico")
	if data, err := os.ReadFile(ext); err == nil {
		return data
	}
	return nil
}
