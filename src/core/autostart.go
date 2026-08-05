package main

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows/registry"
)

// ── 托盘开机自启（注册表 Run 键）────────────────────────────
//
// "开机自启"由两套独立机制组成：
//   1. 服务自启 = 服务 StartType Automatic（由 doToggleAutoStart 控制）
//   2. 托盘自启 = 本文件注册 HKCU Run 键，随当前用户登录启动托盘 exe
//
// 托盘自启的值带 "--startup" 参数，运行时可据此区分"开机自启拉起"与
// "用户双击启动"，从而决定是否主动干预服务状态。

// startupFlag 是托盘开机自启时传入的命令行参数。带该参数启动 = 开机自启拉起，
// 此时托盘只显示图标、不主动安装/启动服务（服务由 Windows 按 Automatic 自动启动）。
const startupFlag = "--startup"

// trayRunKey 是 Windows 开机自启的注册表 Run 键路径（当前用户 HKCU，无需管理员）。
const trayRunKey = `Software\Microsoft\Windows\CurrentVersion\Run`

// trayRunValueName 返回 Run 键下的值名，用服务 ID 避免多个 Cradle 应用互相覆盖。
func trayRunValueName() string {
	return ServiceName()
}

// isTrayAutoStartEnabled 检测托盘 exe 是否已在 Run 键中注册自启。
// 只读，无需管理员。
func isTrayAutoStartEnabled() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, trayRunKey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()

	if _, _, err := k.GetStringValue(trayRunValueName()); err != nil {
		return false
	}
	return true
}

// registerTrayAutoStart 在 HKCU Run 键写入托盘 exe 自启项，值为：
//
//	"<托盘exe完整路径>" --startup
//
// 路径带引号以兼容含空格的安装目录；--startup 参数用于运行时区分开机自启。
// 写入 HKCU，无需管理员权限，符合 Program Files 只读部署（不动程序目录）。
func registerTrayAutoStart() error {
	exePath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("获取托盘 exe 路径失败: %v", err)
	}
	value := `"` + exePath + `" ` + startupFlag

	k, err := registry.OpenKey(registry.CURRENT_USER, trayRunKey, registry.SET_VALUE)
	if err != nil {
		// 键不存在时尝试创建（通常 Run 键已存在，这里兜底）
		k, _, err = registry.CreateKey(registry.CURRENT_USER, trayRunKey, registry.SET_VALUE)
		if err != nil {
			return fmt.Errorf("打开开机自启注册表失败: %v", err)
		}
	}
	defer k.Close()

	if err := k.SetStringValue(trayRunValueName(), value); err != nil {
		return fmt.Errorf("写入开机自启注册表失败: %v", err)
	}
	return nil
}

// unregisterTrayAutoStart 从 HKCU Run 键删除托盘自启项。键不存在时不报错（幂等）。
func unregisterTrayAutoStart() error {
	k, err := registry.OpenKey(registry.CURRENT_USER, trayRunKey, registry.SET_VALUE)
	if err != nil {
		return nil // Run 键不存在，无需删除
	}
	defer k.Close()

	if err := k.DeleteValue(trayRunValueName()); err != nil {
		// registry.ErrNotExist 表示该项本来就不在，视为成功
		return nil
	}
	return nil
}
