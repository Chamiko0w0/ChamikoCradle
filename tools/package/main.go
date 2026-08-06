// Command package 是 ChamikoCradle 的命令行打包工具（薄壳）。
//
// 打包核心逻辑在 internal/packager 共享库中，本命令只负责：
//   - 解析子命令（dist / manager / template / buildlib）
//   - 定位仓库根目录
//   - 把共享库的进度回调接到 stdout
//
// 用法（在 tools/package 目录下）：
//
//	go run . dist       完整打包：从复合容器 cradle.lib 解组件、组装 web 产物到 dist/
//	go run . manager    仅编译托盘 exe 到 dist/
//	go run . template   生成纯净托盘模板（旧式，单段）
//	go run . buildlib   生成复合容器 assets/cradle.lib（加密拼接 cradle.7z + node.7z）
//	go run . buildlib [素材目录]   指定 7z 素材目录（缺省 _cradle_temp_extracted\你要加密+拼装的两个压缩包）
//
// 不依赖任何第三方库，仅用标准库。需要系统 PATH 或 webapp.json 的 goPath 中有 go 工具链。
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"chamiko-cradle-packager"
)

// buildLibMaterialDirName 是 buildlib 默认读取的 7z 素材目录（相对仓库根）。
const buildLibMaterialDirName = "_cradle_temp_extracted\\你要加密+拼装的两个压缩包"

func main() {
	if len(os.Args) < 2 {
		fmt.Println("用法: go run . <dist|manager|template|buildlib> [buildlib素材目录]")
		fmt.Println("  dist       完整打包（构建托盘 + 组装 web 产物到 dist/）")
		fmt.Println("  manager    仅编译托盘 exe 到 dist/")
		fmt.Println("  template   生成纯净托盘模板 cradle.lib（assets 目录）")
		fmt.Println("  buildlib   生成复合容器 assets/cradle.lib（加密拼接 cradle.7z + node.7z）")
		os.Exit(1)
	}

	// 定位仓库根目录（基于 cwd；go run 编译的临时 exe 不在源码目录，不能用 os.Executable）。
	rootDir, err := packager.LocateRootDir()
	if err != nil {
		failf("%v", err)
	}

	opts := packager.PackageOptions{RootDir: rootDir}

	cfg, err := packager.LoadConfig(packager.ResolveRepoPaths(rootDir).ConfigPath)
	if err != nil {
		failf("%v", err)
	}

	// 进度/日志直接打到 stdout。
	logf := func(format string, args ...any) {
		fmt.Printf(format+"\n", args...)
	}

	switch os.Args[1] {
	case "dist":
		if _, err := packager.Package(cfg, opts, logf); err != nil {
			failf("%v", err)
		}
	case "manager":
		if err := packager.BuildManager(cfg, opts, true, logf); err != nil {
			failf("%v", err)
		}
	case "template":
		if _, err := packager.BuildTemplate(cfg, opts, logf); err != nil {
			failf("%v", err)
		}
	case "buildlib":
		// 解析参数：可选 [素材目录] + 可选 --no-node（生成不带 node 段的单段版）。
		materialDir := filepath.Join(rootDir, buildLibMaterialDirName)
		noNode := false
		for _, a := range os.Args[2:] {
			switch a {
			case "--no-node":
				noNode = true
			default:
				if !strings.HasPrefix(a, "-") {
					materialDir = a
					if !filepath.IsAbs(materialDir) {
						materialDir = filepath.Join(rootDir, materialDir)
					}
				}
			}
		}
		// 带 node 段 → assets/cradle.lib（完整版）；不带 → assets/cradle-nonode.lib（单段版）。
		outName := "cradle.lib"
		if noNode {
			outName = "cradle-nonode.lib"
		}
		outPath := filepath.Join(rootDir, "assets", outName)
		node7z := filepath.Join(materialDir, "node.7z")
		if noNode {
			node7z = "" // 强制单段
		}
		n, err := packager.BuildCradleLib(
			filepath.Join(materialDir, "cradle.7z"),
			node7z,
			outPath,
		)
		if err != nil {
			failf("%v", err)
		}
		fmt.Printf("  [OK] 复合容器已生成: %s（%d 段，node 段=%v）\n", outPath, n, !noNode)
	default:
		failf("未知子命令 %q（支持 dist / manager / template / buildlib）", os.Args[1])
	}
}

// failf 打印中文错误信息并退出。
func failf(format string, args ...any) {
	fmt.Printf("\n[ERROR] "+format+"\n", args...)
	os.Exit(1)
}
