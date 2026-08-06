// 免 Go 分发的配套逻辑：
//   - 从用户自备的托盘 zip（扁平结构：exe + app.manifest + icon.ico + LICENSE）解压出干净托盘 exe
//   - 防御性剥离 exe 尾部残留的旧密钥，保证运行时密钥与本包 app.dat 匹配
//   - 定位 node.exe（优先 nodePath，否则 LookPath / 常见安装位置）
//
// 本包只负责"解压复用"，不包含 zip 打包能力（托盘 zip 由用户自行打包）。
// 只依赖标准库。
package packager

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// trayZipDirName 是仓库内托盘 zip 素材的默认目录名（相对仓库根）。
const trayZipDirName = "temp_Zip"

// resolveTrayZip 定位托盘 zip：
//   - 优先 cfg.TrayZip（用户显式指定的绝对/相对路径）
//   - 为空则回退仓库根 temp_Zip/ 下第一个 *.zip
//
// 返回绝对路径；找不到时返回明确错误。
func resolveTrayZip(cfg *WebConfig, rootDir string) (string, error) {
	if cfg.TrayZip != "" {
		p := cfg.TrayZip
		if !filepath.IsAbs(p) {
			p = filepath.Join(rootDir, p)
		}
		if FileExists(p) {
			return p, nil
		}
		return "", fmt.Errorf("webapp.json 配置的托盘 zip 不存在: %s", cfg.TrayZip)
	}
	// 回退到仓库根 temp_Zip/ 下第一个 .zip。
	dir := filepath.Join(rootDir, trayZipDirName)
	if !DirExists(dir) {
		return "", fmt.Errorf("未配置托盘 zip（webapp.json 的 trayZip 为空），且仓库内 %s/ 目录不存在。请先在 webapp.json 配置托盘 zip 路径", dir)
	}
	matches, err := filepath.Glob(filepath.Join(dir, "*.zip"))
	if err != nil || len(matches) == 0 {
		return "", fmt.Errorf("未在 %s/ 下找到 *.zip 托盘素材，请配置 webapp.json 的 trayZip 指向托盘 zip", dir)
	}
	return matches[0], nil
}

// extractTrayExe 从托盘 zip 解压出干净托盘 exe 到 dst 路径。
//
// 托盘 zip 是扁平结构（无顶层文件夹），exe 文件名不固定（如 CradleApp.exe）。
// 这里按扩展名匹配 zip 内第一个 .exe，解压内容写入 dst，并防御性剥离尾部旧密钥。
func extractTrayExe(zipPath, dst string) error {
	// 读取整个文件，探测是否带 CRADLE_ZIP_ 加密容器标记。
	// 加密时先解密成原始 zip 字节，再交给 archive/zip 解压；
	// 未加密（兼容旧托盘 zip）则直接透传。
	raw, err := os.ReadFile(zipPath)
	if err != nil {
		return fmt.Errorf("读取托盘 zip 失败: %v", err)
	}
	zipData, err := DecryptTrayZip(raw)
	if err != nil {
		return err
	}
	zr, err := zip.NewReader(bytes.NewReader(zipData), int64(len(zipData)))
	if err != nil {
		return fmt.Errorf("打开托盘 zip 失败: %v", err)
	}

	var found *zip.File
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if strings.EqualFold(filepath.Ext(f.Name), ".exe") {
			found = f
			break
		}
	}
	if found == nil {
		return fmt.Errorf("托盘 zip %s 中未找到任何 .exe 文件", zipPath)
	}

	outDir := filepath.Dir(dst)
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return fmt.Errorf("创建托盘 exe 输出目录失败: %v", err)
	}
	rc, err := found.Open()
	if err != nil {
		return fmt.Errorf("读取托盘 zip 内 exe 失败: %v", err)
	}
	defer rc.Close()
	data, err := io.ReadAll(rc)
	if err != nil {
		return fmt.Errorf("读取托盘 exe 内容失败: %v", err)
	}
	if err := os.WriteFile(dst, data, 0o755); err != nil {
		return fmt.Errorf("写出托盘 exe 失败: %v", err)
	}

	// 同时把 zip 内的 icon.ico 解压到伪装依赖 @chamiko/runtime 目录下
	// （data/modules/@chamiko/runtime/icon.ico），托盘图标运行时外部加载用，
	// 且与完整性清单同藏在一个"伪装依赖"中，不在 dist 根目录暴露图标文件。
	// 若 zip 无 icon.ico 则不写，托盘回退到系统默认图标（不报错）。
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if strings.EqualFold(filepath.Base(f.Name), "icon.ico") {
			rc, err := f.Open()
			if err != nil {
				return fmt.Errorf("读取托盘 zip 内 icon.ico 失败: %v", err)
			}
			iconData, err := io.ReadAll(rc)
			rc.Close()
			if err != nil {
				return fmt.Errorf("读取托盘 zip 内 icon.ico 失败: %v", err)
			}
			iconPath := filepath.Join(outDir, dataDirName, "modules", filepath.FromSlash(fakeDepName), "icon.ico")
			if err := os.MkdirAll(filepath.Dir(iconPath), 0o755); err != nil {
				return fmt.Errorf("创建托盘图标输出目录失败: %v", err)
			}
			if err := os.WriteFile(iconPath, iconData, 0o644); err != nil {
				return fmt.Errorf("写出托盘 icon.ico 失败: %v", err)
			}
			break
		}
	}
	return nil
}

// stripKeyFromExe 剥离 exe 尾部已存在的 CRADLE_KEY_ 密钥块。
//
// appendKeyToExe 是纯追加、无剥离逻辑。若用户打包的托盘 zip 内 exe 已残留旧密钥
// （比如直接从旧分发包里拷的），运行时读到的是"旧密钥"，与本包 app.dat 不匹配会拒启。
// 这里在 append 新密钥前做防御性剥离。
//
// 注意：不能用 bytes.LastIndex(data, keyMagic) 找"最后一个 magic 出现位置"来截断——
// 托盘源码 crypto.go 里定义 keyMagic = "CRADLE_KEY_"，这个字符串常量会编译进 exe 的
// .rdata 节，若用它作边界会把正常 exe 从中间误截（曾导致 template 编译的 7.4MB exe
// 被砍成 3.8MB 的残缺产物）。正确做法：只剥离"位于文件最末尾的完整密钥块"。
//
// 密钥块 = keyMagic(11) + 32 字节 key = 共 43 字节，且必然在文件最末（appendKeyToExe 纯追加）。
// 仅当文件末尾恰好以 [CRADLE_KEY_ + 32字节] 结束时才剥离；否则（干净 exe、或 magic 只是
// 代码里的常量）原样保留、不重写。
func stripKeyFromExe(exePath string) error {
	data, err := os.ReadFile(exePath)
	if err != nil {
		return fmt.Errorf("读取托盘 exe 失败: %v", err)
	}
	const keyLen = 32 // appendKeyToExe 追加的密钥为 32 字节（AES-256）
	blockLen := len(keyMagic) + keyLen
	if len(data) < blockLen {
		return nil // 文件过短，不可能是密钥块
	}
	tail := data[len(data)-blockLen:]
	if !bytes.HasPrefix(tail, []byte(keyMagic)) {
		return nil // 文件末尾不是完整密钥块，无需处理
	}
	// 文件末尾确实是 CRADLE_KEY_ + 32 字节 key，剥离整个密钥块。
	if err := os.WriteFile(exePath, data[:len(data)-blockLen], 0o755); err != nil {
		return fmt.Errorf("剥离托盘 exe 旧密钥失败: %v", err)
	}
	return nil
}

// resolveNodeExe 定位 node.exe：
//   - 优先 cfg.NodePath（webapp.json 显式指定的 node.exe 完整路径）
//   - 为空则 exec.LookPath("node.exe")
//   - 再回退到常见安装位置（%ProgramFiles%\nodejs、%LOCALAPPDATA%\Programs\nodejs）
//
// 返回 node.exe 完整路径；全失败返回明确错误。
func resolveNodeExe(cfg *WebConfig) (string, error) {
	if cfg.NodePath != "" {
		if FileExists(cfg.NodePath) {
			return cfg.NodePath, nil
		}
		return "", fmt.Errorf("webapp.json 配置的 nodePath 不存在: %s", cfg.NodePath)
	}
	if p, err := exec.LookPath("node.exe"); err == nil && p != "" {
		return p, nil
	}
	// 常见安装位置。
	candidates := []string{
		filepath.Join(os.Getenv("ProgramFiles"), "nodejs", "node.exe"),
		filepath.Join(os.Getenv("LOCALAPPDATA"), "Programs", "nodejs", "node.exe"),
	}
	for _, c := range candidates {
		if FileExists(c) {
			return c, nil
		}
	}
	return "", fmt.Errorf("未配置 nodePath，且系统 PATH 与常见安装位置（Program Files\\nodejs、LOCALAPPDATA\\Programs\\nodejs）均未找到 node.exe。请在 webapp.json 配置 nodePath")
}
