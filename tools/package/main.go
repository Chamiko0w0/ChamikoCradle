// Command package 是 ChamikoCradle 的命令行打包工具（薄壳）。
//
// 打包核心逻辑在 internal/packager 共享库中，本命令只负责：
//   - 解析子命令（dist / manager）
//   - 定位仓库根目录
//   - 把共享库的进度回调接到 stdout
//
// 用法（在 tools/package 目录下）：
//
//	go run . dist       完整打包：构建托盘 exe、构建/复用 web 产物、组装成 dist/
//	go run . manager    仅编译托盘 exe 到 dist/
//	go run . template   生成纯净托盘模板 cradle.lib（assets 目录，加密容器）
//
// 不依赖任何第三方库，仅用标准库。需要系统 PATH 或 webapp.json 的 goPath 中有 go 工具链。
package main

import (
	"fmt"
	"os"

	"chamiko-cradle-packager"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Println("用法: go run . <dist|manager|template>")
		fmt.Println("  dist       完整打包（构建托盘 + 组装 web 产物到 dist/）")
		fmt.Println("  manager    仅编译托盘 exe 到 dist/")
		fmt.Println("  template   生成纯净托盘模板 cradle.lib（assets 目录）")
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
	default:
		failf("未知子命令 %q（支持 dist / manager / template）", os.Args[1])
	}
}

// failf 打印中文错误信息并退出。
func failf(format string, args ...any) {
	fmt.Printf("\n[ERROR] "+format+"\n", args...)
	os.Exit(1)
}
