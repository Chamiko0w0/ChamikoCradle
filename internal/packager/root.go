package packager

import (
	"errors"
	"os"
	"path/filepath"
)

// LocateRootDir 推断 ChamikoCradle 仓库根目录。
// 优先基于当前工作目录推断；返回 error 供 GUI 弹窗而非直接退出。
func LocateRootDir() (string, error) {
	if wd, err := os.Getwd(); err == nil {
		base := filepath.Base(wd)
		parent := filepath.Base(filepath.Dir(wd))
		switch {
		case base == "package" && parent == "tools":
			// tools/package → 上两级为仓库根
			return filepath.Dir(filepath.Dir(wd)), nil
		case base == "packager" && parent == "src":
			// src/packager（GUI 从自身目录运行）→ 上两级为仓库根
			return filepath.Dir(filepath.Dir(wd)), nil
		}
		// 根目录的直接标志：存在 webapp.json + src/core。
		if FileExists(filepath.Join(wd, "webapp.json")) && DirExists(filepath.Join(wd, "src", "core")) {
			return wd, nil
		}
	}
	return "", errors.New("无法定位仓库根目录。请在 ChamikoCradle 根目录或 tools/package 下运行本命令。")
}

// ResolvePaths 返回共享打包所需的绝对路径（供 GUI 展示默认值）。
type RepoPaths struct {
	RootDir     string
	SrcDir      string
	RuntimeDir  string
	DistDir     string
	ConfigPath  string
	TrayZipDir  string // 托盘 zip 素材默认目录（root/temp_Zip）
}

// ResolveRepoPaths 基于仓库根目录解析各关键路径。
func ResolveRepoPaths(rootDir string) RepoPaths {
	return RepoPaths{
		RootDir:    rootDir,
		SrcDir:     filepath.Join(rootDir, "src", "core"),
		RuntimeDir: filepath.Join(rootDir, "runtime"),
		DistDir:    filepath.Join(rootDir, "dist"),
		ConfigPath: filepath.Join(rootDir, "webapp.json"),
		TrayZipDir: filepath.Join(rootDir, trayZipDirName),
	}
}
