// Package packager 提供 ChamikoCradle 的完整打包核心逻辑，
// 供命令行工具（tools/package）与图形化打包器（src/packager）共同复用。
//
// 本包只依赖标准库，不引入任何第三方依赖，也不被 src/core（托盘程序）引用。
package packager

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
)

// WebConfig 对应 webapp.json 的字段（打包用到的全部字段）。
type WebConfig struct {
	AppName           string `json:"appName"`
	ServiceID         string `json:"serviceId"`
	ServiceName       string `json:"serviceName"`
	ServiceDesc       string `json:"serviceDescription"`
	Port              int    `json:"port"`
	LogPath           string `json:"logPath,omitempty"` // 已废弃：运行时固定走 ProgramData 默认日志目录，仅保留字段
	Log               *LogCfg `json:"log,omitempty"`
	ServiceExeName    string `json:"serviceExeName"`
	TrayTitle         string `json:"trayTitle"`
	TrayTooltip       string `json:"trayTooltip"`
	IconFile          string `json:"iconFile"`
	ProjectPath       string `json:"projectPath"`
	NodePath          string `json:"nodePath"`
	GoPath            string `json:"goPath,omitempty"` // 仅 CLI manager（作者侧编译托盘 exe）用，dist 主流程免 Go 已不再需要
	TrayZip           string `json:"trayZip,omitempty"` // 免 Go 复用的托盘 zip 路径（不写入 app.dat，作容器缺失时回退）
	CradleLib         string `json:"cradleLib,omitempty"` // 复合容器路径（缺省 assets/cradle.lib；分不带 node 版可指 cradle-nonode.lib）

	// 打包期兜底后的日志字段（不写入 JSON）。
	LogMode       string `json:"-"`
	LogThreshold  int    `json:"-"`
	LogKeep       int    `json:"-"`
}

// LogCfg 是 webapp.json 里可选的日志轮转配置块。
type LogCfg struct {
	Mode          string `json:"mode"`
	SizeThreshold int    `json:"sizeThreshold"`
	KeepFiles     int    `json:"keepFiles"`
}

// AppIdentity 是写入 dist/app.dat 的最小身份文件。
// 托盘程序运行时读它来定位 ProgramData 目录（C:\ProgramData\CradleApps\<appName>）
// 与服务引擎（data\<serviceExeName>），并取出"出厂默认值"用于首次安装时播种 config.json。
// 它只含部署期身份 + 出厂默认，接收方不编辑；可配置项真正编辑的地方是 ProgramData 的 config.json。
type AppIdentity struct {
	AppName        string           `json:"appName"`
	ServiceID      string           `json:"serviceId"`
	ServiceExeName string           `json:"serviceExeName"`
	IconFile       string           `json:"iconFile"`
	Defaults       RuntimeDefaults  `json:"defaults"`
}

// RuntimeDefaults 是可配置项的"出厂默认值"，随包带进 dist/app.dat。
// 首次安装时托盘把这些值写入 ProgramData\CradleApps\<appName>\config.json，
// 之后 config.json 成为权威配置（接收方直接编辑它），程序目录保持只读。
type RuntimeDefaults struct {
	ServiceName        string     `json:"serviceName,omitempty"`
	ServiceDescription string     `json:"serviceDescription,omitempty"`
	Port               int        `json:"port,omitempty"`
	LogPath            string     `json:"logPath,omitempty"`
	Log                *LogCfg    `json:"log,omitempty"`
	TrayTitle          string     `json:"trayTitle,omitempty"`
	TrayTooltip        string     `json:"trayTooltip,omitempty"`
}

// PackageOptions 控制打包的路径参数。
type PackageOptions struct {
	// RootDir 是 ChamikoCradle 仓库根目录。为空时用 LocateRootDir() 自动定位。
	RootDir string
	// DistDir 是输出目录。为空时默认 RootDir/dist。
	DistDir string
}

// Result 是打包成功后的摘要信息。
type Result struct {
	DistDir string
}

// ProgressFunc 接收打包过程中的日志/步骤输出。
type ProgressFunc func(format string, args ...any)

// failErr 在共享库内代替原 CLI 的 failf（os.Exit），返回 error 而非直接退出，
// 以便 GUI 能捕获错误并用 MessageBox 展示。
func failErr(stepLabel string, err error) error {
	if stepLabel != "" {
		return fmt.Errorf("%s: %v", stepLabel, err)
	}
	return err
}

// LoadConfig 读取 webapp.json，并对 log 缺省字段做兜底（与旧 bat 默认一致）。
func LoadConfig(path string) (*WebConfig, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("webapp.json 不存在或不可读: %v\n请在仓库根目录放置 webapp.json", err)
	}
	cfg := &WebConfig{}
	if err := json.Unmarshal(raw, cfg); err != nil {
		return nil, fmt.Errorf("webapp.json 解析失败: %v", err)
	}
	if cfg.AppName == "" {
		return nil, errors.New("webapp.json 缺少 appName")
	}
	if cfg.ServiceExeName == "" {
		return nil, errors.New("webapp.json 缺少 serviceExeName")
	}
	if cfg.ProjectPath == "" {
		return nil, errors.New("webapp.json 缺少 projectPath（指向 Next.js 项目目录）")
	}
	// log 缺省兜底：mode=roll-by-size / sizeThreshold=10240 / keepFiles=8
	cfg.LogMode = "roll-by-size"
	cfg.LogThreshold = 10240
	cfg.LogKeep = 8
	if cfg.Log != nil {
		if cfg.Log.Mode != "" {
			cfg.LogMode = cfg.Log.Mode
		}
		if cfg.Log.SizeThreshold > 0 {
			cfg.LogThreshold = cfg.Log.SizeThreshold
		}
		if cfg.Log.KeepFiles > 0 {
			cfg.LogKeep = cfg.Log.KeepFiles
		}
	}
	return cfg, nil
}

// SaveConfig 把配置写回 webapp.json（格式化缩进）。
func SaveConfig(cfg *WebConfig, path string) error {
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("配置序列化失败: %v", err)
	}
	return os.WriteFile(path, raw, 0o644)
}

// WriteAppConfig 由完整的 webapp.json（WebConfig）生成最小身份文件 dist/app.dat。
//
// 明文部分只保留 key 一个字段；身份（appName/serviceId/serviceExeName/iconFile）与
// 出厂默认值（defaults 内的 serviceName/serviceDescription/trayTitle/trayTooltip，
// 以及 port/log/logPath）全部用 AES-GCM 加密进 key 字段。
// 密钥由打包方随机生成并追加到入口 exe 尾部，运行时从 exe 尾部取密钥解密。
// app.dat 明文不再暴露 port/log，避免接收方误以为能直接改明文、改了却破坏身份；
// 可配置项统一通过 ProgramData 的 config.json 修改（config.json 不在校验范围内）。
func WriteAppConfig(cfg *WebConfig, path string, key []byte) error {
	// 明文：仅 key 字段。
	plain := map[string]any{}
	// 加密内容：身份 + 全部出厂默认值（含 port/log/logPath）。
	id := AppIdentity{
		AppName:        cfg.AppName,
		ServiceID:      cfg.ServiceID,
		ServiceExeName: cfg.ServiceExeName,
		IconFile:       cfg.IconFile,
		Defaults: RuntimeDefaults{
			ServiceName:        cfg.ServiceName,
			ServiceDescription: cfg.ServiceDesc,
			Port:               cfg.Port,
			LogPath:            cfg.LogPath,
			Log:                cfg.Log,
			TrayTitle:          cfg.TrayTitle,
			TrayTooltip:        cfg.TrayTooltip,
		},
	}
	raw, err := json.Marshal(id)
	if err != nil {
		return fmt.Errorf("身份序列化失败: %v", err)
	}
	enc, err := aesGCMEncrypt(key, raw)
	if err != nil {
		return fmt.Errorf("身份加密失败: %v", err)
	}
	plain["key"] = enc
	out, err := json.MarshalIndent(plain, "", "  ")
	if err != nil {
		return fmt.Errorf("app.dat 序列化失败: %v", err)
	}
	return os.WriteFile(path, out, 0o644)
}

// TrayExeName 返回入口管理程序的 exe 文件名。
func TrayExeName(cfg *WebConfig) string { return cfg.AppName + ".exe" }

// resolveDistDir 返回输出目录（优先 opts.DistDir，否则 RootDir/dist）。
func resolveDistDir(opts PackageOptions) (string, error) {
	if opts.DistDir != "" {
		return opts.DistDir, nil
	}
	root, err := resolveRootDir(opts)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "dist"), nil
}

// resolveRootDir 返回仓库根目录（优先 opts.RootDir，否则自动定位）。
func resolveRootDir(opts PackageOptions) (string, error) {
	if opts.RootDir != "" {
		return opts.RootDir, nil
	}
	return LocateRootDir()
}

// runCommand 运行命令并实时输出到 logf。
func runCommand(dir, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	// GUI（src/packager）调用时父进程无控制台：不隐藏则 Windows 会为子进程
	// （go/node/rsrc 等）新建可见的 cmd 窗口。加 HideWindow 保证静默后台执行。
	// （此前误以为 HideWindow 是闪退元凶，实为 Synchronize 问题，已改同步执行，可安全恢复。）
	if runtime.GOOS == "windows" {
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	}
	return cmd.Run()
}

// runCommandLogged 运行命令，把输出流交给自定义 writer（GUI 会传入管道），否则用 os.Stdout/Stderr。
func runCommandLogged(dir, name string, args ...string) error {
	return runCommand(dir, name, args...)
}

// which 判断可执行文件是否存在于 PATH 或给定目录中。
func which(dir, name string) string {
	if dir != "" {
		p := filepath.Join(dir, name)
		if FileExists(p) {
			return p
		}
	}
	exeName := name
	if runtime.GOOS == "windows" {
		exeName += ".exe"
	}
	if p, err := exec.LookPath(exeName); err == nil {
		return p
	}
	return ""
}

// ============================================================
// manager：单独编译托盘 exe（复刻 build-manager.bat）
// ============================================================

// BuildManager 编译托盘 exe 到 dist 目录。embed 为 true 时用 rsrc 嵌入 icon/manifest。
func BuildManager(cfg *WebConfig, opts PackageOptions, embed bool, logf ProgressFunc) error {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	logf("==========================================")
	logf("  Building ChamikoCradle Manager (Win32)")
	logf("==========================================")

	outExe := TrayExeName(cfg)
	logf("[INFO] Output exe: %s", outExe)

	dist, err := resolveDistDir(opts)
	if err != nil {
		return err
	}
	root, err := resolveRootDir(opts)
	if err != nil {
		return err
	}
	srcDir := filepath.Join(root, "src", "core")
	assetDir := filepath.Join(root, assetDirName)

	// 解析 go 工具链。
	goBin, err := resolveGo(cfg)
	if err != nil {
		return err
	}

	if err := buildManagerExe(goBin, srcDir, assetDir, dist, outExe, "", "", embed, logf); err != nil {
		return err
	}
	logf("\n[OK] Build successful!")
	logf("Output: dist\\%s", outExe)
	return nil
}

// buildManagerExe 编译托盘 exe 到 distDir。若 embed==false 则跳过 rsrc 嵌入。
// iconOverride / manifestOverride 非空时覆盖默认的 assetDir 资源（用于从资源目录编译纯净模板）。
// assetDir 为编译期资源目录（assets/），存放默认 icon.ico / app.manifest。
func buildManagerExe(goBin, srcDir, assetDir, distDir, outExe, iconOverride, manifestOverride string, embed bool, logf ProgressFunc) error {
	if !DirExists(srcDir) {
		return fmt.Errorf("源码目录不存在: %s", srcDir)
	}

	// 确保 rsrc 可用。
	rsrc := which("", "rsrc")
	if rsrc == "" {
		logf("  [INFO] Installing rsrc tool...")
		if err := runCommand("", goBin, "install", "github.com/akavel/rsrc@latest"); err != nil {
			return fmt.Errorf("安装 rsrc 失败: %v", err)
		}
		rsrc = which("", "rsrc")
		if rsrc == "" {
			return errors.New("安装 rsrc 后仍无法找到，请检查 GOPATH/bin 是否在 PATH 中")
		}
	}

	// 清理旧的 rsrc.syso（rsrc -o 会覆盖，但保险起见）。
	_ = os.Remove(filepath.Join(srcDir, "rsrc.syso"))

	if embed {
		icon := filepath.Join(assetDir, "icon.ico")
		manifest := filepath.Join(assetDir, "app.manifest")
		if iconOverride != "" {
			icon = iconOverride
		}
		if manifestOverride != "" {
			manifest = manifestOverride
		}
		switch {
		case FileExists(icon) && FileExists(manifest):
			logf("  [INFO] Embedding icon and manifest...")
			if err := runCommand(srcDir, rsrc, "-ico", icon, "-manifest", manifest, "-o", "rsrc.syso"); err != nil {
				return fmt.Errorf("rsrc 嵌入 icon/manifest 失败: %v", err)
			}
			logf("  [OK] Icon and manifest embedded.")
		case FileExists(icon):
			logf("  [INFO] Embedding icon only (no manifest)...")
			if err := runCommand(srcDir, rsrc, "-ico", icon, "-o", "rsrc.syso"); err != nil {
				return fmt.Errorf("rsrc 嵌入 icon 失败: %v", err)
			}
		case FileExists(manifest):
			logf("  [INFO] Embedding manifest only (no icon)...")
			if err := runCommand(srcDir, rsrc, "-manifest", manifest, "-o", "rsrc.syso"); err != nil {
				return fmt.Errorf("rsrc 嵌入 manifest 失败: %v", err)
			}
		default:
			logf("  [WARN] icon.ico / app.manifest not found, building without embedded resources")
		}
	}

	// 确保依赖拉齐。
	logf("  [INFO] Ensuring go dependencies (go mod tidy)...")
	if err := runCommand(srcDir, goBin, "mod", "tidy"); err != nil {
		return fmt.Errorf("go mod tidy 失败: %v", err)
	}

	// 构建（输出到 dist 目录）。
	outPath := filepath.Join(distDir, outExe)
	if err := os.MkdirAll(distDir, 0o755); err != nil {
		return fmt.Errorf("无法创建 dist/ 目录: %v", err)
	}
	logf("  [INFO] Building manager exe...")
	cmd := exec.Command(goBin, "build", "-ldflags=-s -w -H windowsgui", "-o", outPath, ".")
	cmd.Dir = srcDir
	cmd.Env = append(os.Environ(), "GOOS=windows", "GOARCH=amd64", "CGO_ENABLED=0")
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if runtime.GOOS == "windows" {
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	}
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("Go build 失败: %v", err)
	}
	logf("  [OK] %s built successfully.", outExe)
	return nil
}

// resolveGo 确定 go 可执行文件：优先 webapp.json 的 goPath，否则用系统 PATH。
func resolveGo(cfg *WebConfig) (string, error) {
	if cfg.GoPath != "" {
		if !DirExists(cfg.GoPath) {
			return "", fmt.Errorf("webapp.json 配置的 goPath 不存在: %s", cfg.GoPath)
		}
		if g := filepath.Join(cfg.GoPath, "go.exe"); FileExists(g) {
			return g, nil
		}
		if g := filepath.Join(cfg.GoPath, "go"); FileExists(g) {
			return g, nil
		}
		return "", fmt.Errorf("goPath 下未找到 go 可执行文件: %s", cfg.GoPath)
	}
	g := which("", "go")
	if g == "" {
		return "", errors.New("go 不在 PATH 中且 webapp.json 未配置 goPath")
	}
	return g, nil
}

// resolveNode 确定 node 可执行文件：优先 webapp.json 的 nodePath，否则用系统 PATH。
func resolveNode(cfg *WebConfig) (string, error) {
	if cfg.NodePath != "" {
		if !FileExists(cfg.NodePath) {
			return "", fmt.Errorf("webapp.json 配置的 nodePath 不存在: %s", cfg.NodePath)
		}
		return cfg.NodePath, nil
	}
	n := which("", "node")
	if n == "" {
		return "", errors.New("node 不在 PATH 中且 webapp.json 未配置 nodePath")
	}
	return n, nil
}

// ============================================================
// dist：完整打包（复刻 package-dist.bat 的 8 步）
// ============================================================

// Package 执行完整 dist 打包，返回结果摘要。
func Package(cfg *WebConfig, opts PackageOptions, logf ProgressFunc) (*Result, error) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	logf("============================================")
	logf("  ChamikoCradle - Package for Distribution")
	logf("============================================")

	dist, err := resolveDistDir(opts)
	if err != nil {
		return nil, err
	}
	root, err := resolveRootDir(opts)
	if err != nil {
		return nil, err
	}
	runtimeDir := filepath.Join(root, "runtime")

	logf("[0/8] Reading webapp.json...")
	logf("  [OK] Hosting: %s  (service=%s, port=%d, svc=%s)",
		cfg.AppName, cfg.ServiceID, cfg.Port, cfg.ServiceExeName)

	// 校验 projectPath。
	if !DirExists(cfg.ProjectPath) {
		return nil, fmt.Errorf("projectPath 不存在: %s", cfg.ProjectPath)
	}
	standaloneServer := filepath.Join(cfg.ProjectPath, ".next", "standalone", "server.js")

	// ---- Step 1: 清理并重建 dist/ ----
	step(logf, 1, 8, "Preparing dist/ directory...")
	if err := os.RemoveAll(dist); err != nil {
		return nil, failErr("清理 dist/ 失败", err)
	}
	// dataDir = dist\data（原 runtime，放 node.exe/服务引擎/modules）
	// webDir  = dist\data\web（整个 Next.js standalone 挪进这里）
	dataDir := filepath.Join(dist, dataDirName)
	webDir := filepath.Join(dataDir, webDirName)
	if err := os.MkdirAll(webDir, 0o755); err != nil {
		return nil, failErr("创建 dist/ 失败", err)
	}
	logf("  [OK] dist/ directory created.")

	// ---- Step 2: 从复合容器 cradle.lib 解出托盘 exe / 服务引擎 / node.exe ----
	step(logf, 2, 8, "Extracting components from composite cradle.lib...")
	// 统一解包到独立临时目录，组件随后按步拷到 dist 对应位置。
	libWorkDir := filepath.Join(dist, ".lib_tmp")
	_ = os.RemoveAll(libWorkDir)
	if err := os.MkdirAll(libWorkDir, 0o755); err != nil {
		return nil, failErr("创建容器解包临时目录失败", err)
	}
	defer os.RemoveAll(libWorkDir)
	libPath := cfg.CradleLib
	if libPath != "" && !filepath.IsAbs(libPath) {
		libPath = filepath.Join(root, libPath)
	}
	if libPath == "" {
		libPath = filepath.Join(root, assetDirName, "cradle.lib")
	}
	logf("  [OK] 复合容器: %s", libPath)
	comps, err := ExtractCradleLib(root, libPath, libWorkDir)
	if err != nil {
		return nil, failErr("从复合容器 cradle.lib 解组件失败", err)
	}

	// ---- Step 2a: 托盘 exe ----
	trayExeOut := filepath.Join(dist, TrayExeName(cfg))
	if comps != nil && comps.TrayExe != "" {
		if err := copyFile(comps.TrayExe, trayExeOut); err != nil {
			return nil, failErr("拷贝托盘 exe 失败", err)
		}
		logf("  [OK] %s extracted from cradle.lib (clean exe)", TrayExeName(cfg))
	} else {
		// 回退：从托盘 zip 解压干净托盘 exe（免 Go 编译）。
		logf("  [INFO] 未从 cradle.lib 获得托盘 exe，回退到托盘 zip...")
		trayZip, err := resolveTrayZip(cfg, root)
		if err != nil {
			return nil, err
		}
		logf("  [OK] Tray zip: %s", trayZip)
		if err := extractTrayExe(trayZip, trayExeOut); err != nil {
			return nil, failErr("从托盘 zip 解压托盘 exe 失败", err)
		}
		logf("  [OK] %s extracted from tray zip (clean exe)", TrayExeName(cfg))
	}
	// 防御性剥离 exe 尾部残留的旧密钥，保证运行时密钥与本包 app.dat 匹配。
	if err := stripKeyFromExe(trayExeOut); err != nil {
		return nil, failErr("剥离托盘 exe 旧密钥失败", err)
	}

	// ---- Step 3: 确保 standalone 产物存在，缺失则构建 ----
	step(logf, 3, 8, "Checking standalone build at:")
	logf("  %s", standaloneServer)
	if FileExists(standaloneServer) {
		logf("  [OK] standalone build found, skipping build.")
	} else {
		logf("  [INFO] standalone build not found. Running npm run build in project...")
		nodeBin, err := resolveNode(cfg)
		if err != nil {
			return nil, err
		}
		npmCli := filepath.Join(cfg.ProjectPath, "node_modules", "npm", "bin", "npm-cli.js")
		if !FileExists(npmCli) {
			return nil, fmt.Errorf("未找到 npm-cli.js: %s（项目是否已 npm install?）", npmCli)
		}
		// 用 node 直接跑 npm-cli.js，绕开 npm.cmd。
		logf("  [INFO] Running npm run build via node...")
		if err := runCommand(cfg.ProjectPath, nodeBin, npmCli, "run", "build"); err != nil {
			return nil, fmt.Errorf("npm run build 失败（项目目录: %s）", cfg.ProjectPath)
		}
		if !FileExists(standaloneServer) {
			return nil, errors.New("构建成功但未找到 standalone/server.js。请确认 next.config.js 配置了 output:'standalone'")
		}
		logf("  [OK] Standalone build ready.")
	}

	// ---- Step 4: 把 standalone 平铺展开到 dist/ ----
	step(logf, 4, 8, "Flattening standalone web app into dist/...")
	saDir := filepath.Join(cfg.ProjectPath, ".next", "standalone")
	if !DirExists(saDir) {
		return nil, fmt.Errorf("standalone 目录不存在: %s", saDir)
	}
	// 整个 standalone 挪进 data\web\（server.js + package.json + .next），
	// 让 dist 根目录不再直接暴露 Node/Next.js 打包痕迹。server.js 用
	// process.chdir(__dirname)，相对 .next/package.json 关系不变即可正常启动。
	if FileExists(filepath.Join(saDir, "server.js")) {
		if err := copyFile(filepath.Join(saDir, "server.js"), filepath.Join(webDir, "server.js")); err != nil {
			return nil, failErr("拷贝 server.js 失败", err)
		}
		logf("  [OK] data/web/server.js")
	}
	if FileExists(filepath.Join(saDir, "package.json")) {
		if err := copyFile(filepath.Join(saDir, "package.json"), filepath.Join(webDir, "package.json")); err != nil {
			return nil, failErr("拷贝 package.json 失败", err)
		}
		logf("  [OK] data/web/package.json")
	}
	if DirExists(filepath.Join(saDir, "node_modules")) {
		logf("  Copying standalone node_modules to data/modules ...")
		excl := map[string]bool{".cache": true, ".bin": true, "@types": true,
			"typescript": true, "autoprefixer": true, "postcss": true, "tailwindcss": true}
		// eslint* 前缀排除。
		exclPrefix := []string{"eslint"}
		n, err := CopyTreeFiltered(filepath.Join(saDir, "node_modules"),
			filepath.Join(dataDir, "modules"), excl, exclPrefix)
		if err != nil {
			logf("  [WARNING] 拷贝 modules 有部分失败: %v（已拷贝 %d 项）", err, n)
		} else {
			logf("  [OK] data/modules/ (copied %d entries)", n)
		}
	} else {
		logf("  [WARNING] standalone node_modules not found!")
	}
	if DirExists(filepath.Join(saDir, ".next")) {
		logf("  Copying standalone .next/ ...")
		if err := copyTree(filepath.Join(saDir, ".next"), filepath.Join(webDir, ".next")); err != nil {
			return nil, failErr("拷贝 standalone .next 失败", err)
		}
		logf("  [OK] data/web/.next/ copied from standalone")
	}

	// ---- Step 5: 拷贝外部 static 与 public ----
	step(logf, 5, 8, "Copying static assets and public folder...")
	if DirExists(filepath.Join(cfg.ProjectPath, ".next", "static")) {
		logf("  Copying project .next/static to data/web/.next/static ...")
		if err := copyTree(filepath.Join(cfg.ProjectPath, ".next", "static"),
			filepath.Join(webDir, ".next", "static")); err != nil {
			return nil, failErr("拷贝 .next/static 失败", err)
		}
		logf("  [OK] data/web/.next/static/")
	} else {
		logf("  [INFO] No external .next/static found. Skipping.")
	}
	if DirExists(filepath.Join(cfg.ProjectPath, "public")) {
		logf("  Copying project public/ to data/web/public ...")
		if err := copyTree(filepath.Join(cfg.ProjectPath, "public"),
			filepath.Join(webDir, "public")); err != nil {
			return nil, failErr("拷贝 public/ 失败", err)
		}
		logf("  [OK] data/web/public/")
	} else {
		logf("  [INFO] No public/ folder in project. Skipping.")
	}

	// ---- Step 6: 拷贝 node.exe（优先容器 node 段，否则本地环境/系统 node）----
	step(logf, 6, 8, "Preparing node.exe (container node segment, else local env)...")
	nodeCopied := false
	if comps != nil && comps.NodeExe != "" {
		if err := copyFile(comps.NodeExe, filepath.Join(dataDir, "node.exe")); err != nil {
			return nil, failErr("拷贝容器内 node.exe 失败", err)
		}
		logf("  [OK] data/node.exe (from cradle.lib node segment)")
		nodeCopied = true
	}
	if !nodeCopied {
		logf("  [INFO] 容器未含 node 段，回退到本地 node 环境...")
		nodeBin, err := resolveNodeExe(cfg)
		if err != nil {
			return nil, failErr("定位 node.exe 失败", err)
		}
		logf("  [OK] node.exe: %s", nodeBin)
		if err := copyFile(nodeBin, filepath.Join(dataDir, "node.exe")); err != nil {
			return nil, failErr("拷贝 node.exe 失败", err)
		}
		logf("  [OK] data/node.exe")
	}

	// ---- Step 7: 拷贝服务引擎模板 + LICENSE ----
	step(logf, 7, 8, fmt.Sprintf("Preparing service engine (%s)...", cfg.ServiceExeName))
	svcCopied := false
	if comps != nil && comps.ServiceExe != "" {
		if err := copyFile(comps.ServiceExe, filepath.Join(dataDir, cfg.ServiceExeName)); err != nil {
			return nil, failErr("拷贝容器内服务引擎失败", err)
		}
		logf("  [OK] data/%s (from cradle.lib)", cfg.ServiceExeName)
		svcCopied = true
	}
	if !svcCopied {
		if FileExists(filepath.Join(runtimeDir, "x64.exe")) {
			if err := copyFile(filepath.Join(runtimeDir, "x64.exe"),
				filepath.Join(dataDir, cfg.ServiceExeName)); err != nil {
				return nil, failErr("拷贝服务引擎模板失败", err)
			}
			logf("  [OK] data/%s ready", cfg.ServiceExeName)
		} else {
			logf("  [ERROR] runtime/x64.exe template not found!")
		}
	}
	// LICENSE：优先用容器 cradle 段内的，否则回退仓库根 LICENSE。
	licSrc := filepath.Join(root, "LICENSE")
	if comps != nil && comps.License != "" {
		licSrc = comps.License
	}
	if FileExists(licSrc) {
		if err := copyFile(licSrc, filepath.Join(dist, "LICENSE")); err != nil {
			return nil, failErr("拷贝 LICENSE 失败", err)
		}
		logf("  [OK] LICENSE (MIT license + third-party notices)")
	}
	// 生成每包独立的随机 AES-256 密钥，用于加密 app.json 的身份与产物完整性清单。
	key, err := generateKey()
	if err != nil {
		return nil, failErr("生成密钥失败", err)
	}

	// 程序目录只放最小身份文件 app.dat（明文 port/log + 加密 key），不再整份拷入 webapp.json。
	// 可配置项以 ProgramData 的 config.json 为权威，程序目录保持只读。
	// 身份文件用 app.dat 命名（而非 app.json），更不易被普通人当作配置直接修改。
	if err := WriteAppConfig(cfg, filepath.Join(dist, identityFileName), key); err != nil {
		return nil, failErr("生成身份文件失败", err)
	}
	logf("  [OK] %s (encrypted identity + plaintext port/log)", identityFileName)

	// 把密钥追加到入口（托盘）exe 尾部，运行时从自身 exe 尾部读取解密。
	if err := appendKeyToExe(filepath.Join(dist, TrayExeName(cfg)), key); err != nil {
		return nil, failErr("追加密钥到入口 exe 失败", err)
	}
	logf("  [OK] key appended to %s", TrayExeName(cfg))

	// ---- Step 8: 清理 + 校验 ----
	step(logf, 8, 8, "Cleaning up...")
	delGlob(webDir, ".next", "*.map")
	delGlob(webDir, ".next", "*.tsbuildinfo")
	_ = os.RemoveAll(filepath.Join(dataDir, "modules", ".cache"))
	logf("  [OK] Cleanup complete.")

	// 生成完整性清单（在清理之后，反映最终受保护文件内容）。
	// 受保护文件：data/web/server.js、data/web/.next/server、托盘 exe、服务 exe、LICENSE、app.dat。
	// 清单伪装成 node_modules 里的依赖 @chamiko/runtime，避免暴露明显校验清单。
	manifest, err := buildManifest(dist, cfg, key)
	if err != nil {
		return nil, failErr("生成完整性清单失败", err)
	}
	if err := writeManifestAsFakeDependency(manifest, dist); err != nil {
		return nil, failErr("写入完整性清单失败", err)
	}
	logf("  [OK] integrity checksum (data/modules/@chamiko/runtime, %d files protected)", len(manifest.Files))

	logf("\n  Verifying package integrity...")
	required := []string{
		filepath.Join(dist, TrayExeName(cfg)),
		filepath.Join(dist, dataDirName, webDirName, "server.js"),
		filepath.Join(dist, dataDirName, webDirName, ".next"),
		filepath.Join(dist, dataDirName, "modules"),
		filepath.Join(dist, dataDirName, "node.exe"),
		filepath.Join(dist, dataDirName, cfg.ServiceExeName),
	}
	missing := 0
	for _, p := range required {
		if !DirExists(p) && !FileExists(p) {
			logf("    [MISSING] %s", p)
			missing++
		}
	}
	if missing > 0 {
		logf("  [WARNING] %d required file(s) missing!", missing)
	} else {
		logf("  [OK] All required files present.")
	}

	logf("\n============================================")
	logf("  Distribution Package Ready!")
	logf("============================================")
	logf("  Hosting:  %s", cfg.AppName)
	logf("  Service:  %s  (port %d)", cfg.ServiceID, cfg.Port)
	logf("  Location: %s", dist)
	logf("  To distribute: zip the dist/ folder and share.")
	logf("============================================")
	return &Result{DistDir: dist}, nil
}

// step 打印 [n/N] 步骤提示。
func step(logf ProgressFunc, n, total int, msg string) {
	logf("\n[%d/%d] %s", n, total, msg)
}

// ============================================================
// template：生成纯净托盘模板 cradle.lib（assets 目录）
// ============================================================

// 编译期资源/产物目录名（仓库根下）。
const assetDirName = "assets"

// BuildTemplate 生成纯净托盘模板 cradle.lib：
//
//	1. 用 assets 目录的 icon.ico + app.manifest 编译纯净托盘 exe（不 append 密钥）
//	2. 组装扁平 zip：app.manifest + CradleApp.exe + icon.ico + LICENSE
//	3. 用写死密钥加密整个 zip（EncryptTrayZip）
//	4. 输出到 assets/cradle.lib
//
// 该模板作为免 Go 打包复用的"纯净托盘源"，不携带任何特定项目密钥。
func BuildTemplate(cfg *WebConfig, opts PackageOptions, logf ProgressFunc) (*Result, error) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	logf("============================================")
	logf("  ChamikoCradle - Build Clean Tray Template")
	logf("============================================")

	root, err := resolveRootDir(opts)
	if err != nil {
		return nil, err
	}
	srcDir := filepath.Join(root, "src", "core")
	matDir := filepath.Join(root, assetDirName)
	dist, err := resolveDistDir(opts)
	if err != nil {
		return nil, err
	}

	// 纯净模板使用通用 CradleApp 身份（webapp_template.json），
	// 不依赖当前 webapp.json（可能是某个具体项目，如 TestQWQ）。
	// 这样模板 exe 恒为 CradleApp.exe，作为可复用纯净源。
	tplCfg, err := LoadConfig(filepath.Join(root, "webapp_template.json"))
	if err != nil {
		return nil, failErr("加载 webapp_template.json（模板身份）失败", err)
	}
	// 覆盖传入 cfg 的身份字段（编译名、图标名均以模板为准）。
	cfg = &WebConfig{
		AppName:        tplCfg.AppName,
		ServiceID:      tplCfg.ServiceID,
		ServiceExeName: tplCfg.ServiceExeName,
		IconFile:       tplCfg.IconFile,
		GoPath:         cfg.GoPath, // go 工具链仍用当前 webapp.json 配置
	}
	// 编译输出用独立临时目录，避免污染正式 dist/。
	tmpDir := filepath.Join(dist, ".template_tmp")
	_ = os.RemoveAll(tmpDir)
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return nil, failErr("创建模板临时目录失败", err)
	}
	defer os.RemoveAll(tmpDir)
	// rsrc 会在 src/core 生成 rsrc.syso 构建副作用，模板流程结束后清理。
	defer os.Remove(filepath.Join(srcDir, "rsrc.syso"))

	// assets 资源文件校验。
	matIcon := filepath.Join(matDir, "icon.ico")
	matManifest := filepath.Join(matDir, "app.manifest")
	matLicense := filepath.Join(matDir, "LICENSE")
	for _, p := range []string{matIcon, matManifest, matLicense} {
		if !FileExists(p) {
			return nil, fmt.Errorf("assets 目录缺少文件: %s", p)
		}
	}

	// ---- Step 1: 编译纯净托盘 exe ----
	step(logf, 1, 4, "Building clean tray exe (CradleApp.exe, no key)...")
	goBin, err := resolveGo(cfg)
	if err != nil {
		return nil, err
	}
	tmpExe := filepath.Join(tmpDir, TrayExeName(cfg))
	// 用 assets 的 icon.ico 与 app.manifest 覆盖默认资源。
	if err := buildManagerExe(goBin, srcDir, matDir, tmpDir, TrayExeName(cfg), matIcon, matManifest, true, logf); err != nil {
		return nil, failErr("编译纯净托盘 exe 失败", err)
	}
	// 防御性剥离（纯净 exe 本应无密钥，若有残留则清掉）。
	if err := stripKeyFromExe(tmpExe); err != nil {
		return nil, failErr("剥离纯净托盘 exe 旧密钥失败", err)
	}
	logf("  [OK] %s built (clean, no key)", TrayExeName(cfg))

	// ---- Step 2: 组装扁平 zip ----
	step(logf, 2, 4, "Assembling flat tray zip...")
	zipPath := filepath.Join(tmpDir, "tray.zip")
	if err := buildFlatTrayZip(zipPath, tmpExe, matManifest, matIcon, matLicense); err != nil {
		return nil, failErr("组装托盘 zip 失败", err)
	}
	logf("  [OK] flat tray zip assembled")

	// ---- Step 3: 加密整个 zip ----
	step(logf, 3, 4, "Encrypting tray zip (CRADLE_DLL_ container)...")
	zipData, err := os.ReadFile(zipPath)
	if err != nil {
		return nil, failErr("读取托盘 zip 失败", err)
	}
	enc, err := EncryptTrayZip(zipData)
	if err != nil {
		return nil, failErr("加密托盘 zip 失败", err)
	}

	// ---- Step 4: 输出 cradle.lib ----
	step(logf, 4, 4, "Writing assets/cradle.lib ...")
	outPath := filepath.Join(matDir, "cradle.lib")
	if err := os.WriteFile(outPath, enc, 0o644); err != nil {
		return nil, failErr("写出 cradle.lib 失败", err)
	}

	logf("\n============================================")
	logf("  Clean Tray Template Ready!")
	logf("============================================")
	logf("  Output: %s", outPath)
	logf("  Contents: %s + app.manifest + icon.ico + LICENSE", TrayExeName(cfg))
	logf("  Encrypted: CRADLE_DLL_ container (fixed key)")
	logf("  Used by: go run . dist (extractTrayExe decrypts it)")
	logf("============================================")
	return &Result{DistDir: matDir}, nil
}

// buildFlatTrayZip 把纯净托盘 exe、manifest、icon、LICENSE 组装成扁平 zip。
// zip 内文件名：app.manifest / <exe>.exe / icon.ico / LICENSE（icon 统一命名 icon.ico）。
func buildFlatTrayZip(zipPath, exePath, manifestPath, iconPath, licensePath string) error {
	out, err := os.Create(zipPath)
	if err != nil {
		return fmt.Errorf("创建托盘 zip 失败: %v", err)
	}
	defer out.Close()
	zw := zip.NewWriter(out)

	addFile := func(name, src string) error {
		data, err := os.ReadFile(src)
		if err != nil {
			return fmt.Errorf("读取 %s 失败: %v", src, err)
		}
		w, err := zw.Create(name)
		if err != nil {
			return fmt.Errorf("zip 写入 %s 失败: %v", name, err)
		}
		_, err = w.Write(data)
		return err
	}
	entries := []struct {
		name, src string
	}{
		{"app.manifest", manifestPath},
		{filepath.Base(exePath), exePath},
		{"icon.ico", iconPath},
		{"LICENSE", licensePath},
	}
	for _, e := range entries {
		if err := addFile(e.name, e.src); err != nil {
			return err
		}
	}
	return zw.Close()
}
