// Package main 实现 ChamikoCradle 的图形化打包器（Walk declarative 重设计版）。
//
// 使用 lxn/walk（declarative）构建 Windows 原生 GUI：
//   - 全部使用系统原生 Win32 控件（文件/目录选择框是系统原生的）；
//   - 产物体积小、编译快、Common Controls 6 视觉风格；
//   - 通过 app.manifest 声明 PerMonitorV2 DPI 感知，按系统 DPI 放大窗口尺寸与字号；
//   - 后台打包用 goroutine + 主窗口 Synchronize 线程安全刷新日志，不卡 UI。
//
// 打包核心逻辑复用 internal/packager（chamiko-cradle-packager），本包只是 UI 壳。
//
// 布局原则：
//   - 单窗口 Border：中心=表单 4 个分组（标签列 100px 宽 + 输入列自适应）；
//   - 底部=操作按钮栏（主按钮右对齐、强调色）与日志区（多行只读、固定最小高度）；
//   - 不使用 ScrollView —— 窗口设计为装下所有内容，按 DPI 自适应放大。
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"github.com/lxn/walk"
	. "github.com/lxn/walk/declarative"

	"chamiko-cradle-packager"
)

var (
	user32              = syscall.NewLazyDLL("user32.dll")
	procGetDpiForSystem = user32.NewProc("GetDpiForSystem")
)

// systemDPI 返回当前系统 DPI（96=100%，144=150%）。失败时回退 96。
func systemDPI() int {
	if procGetDpiForSystem.Find() == nil {
		if dpi, _, _ := procGetDpiForSystem.Call(); dpi != 0 {
			return int(dpi)
		}
	}
	return 96
}

func dpiScale() float64 { return float64(systemDPI()) / 96.0 }
func dpiInt(v int) int  { return int(float64(v) * dpiScale()) }

// form 保存主窗口所有控件引用，字段与 webapp.json 一一对应。
type form struct {
	// 项目与应用
	projectPath *walk.LineEdit
	appName     *walk.LineEdit
	serviceID   *walk.LineEdit
	serviceName *walk.LineEdit
	// 服务与托盘
	serviceDesc    *walk.LineEdit
	port           *walk.LineEdit
	serviceExeName *walk.LineEdit
	trayTitle      *walk.LineEdit
	trayTip        *walk.LineEdit
	// 环境与输出
	nodePath *walk.LineEdit
	trayZip  *walk.LineEdit
	iconFile *walk.LineEdit
	distDir  *walk.LineEdit
	// 日志配置
	logMode      *walk.ComboBox
	logThreshold *walk.LineEdit
	logKeep      *walk.LineEdit
	// 操作与日志区
	loadBtn   *walk.PushButton
	saveBtn   *walk.PushButton
	buildBtn  *walk.PushButton
	logArea   *walk.TextEdit
}

type appState struct {
	rootDir string
	cfg     *packager.WebConfig
	form    *form
	win     *walk.MainWindow
	busy    bool
	logFile *os.File
}

func main() {
	st := &appState{form: &form{}}

	rootDir, err := packager.LocateRootDir()
	if err != nil {
		walk.MsgBox(nil, "错误", err.Error(), walk.MsgBoxIconError)
		return
	}
	st.rootDir = rootDir

	mw := &walk.MainWindow{}
	st.win = mw
	if _, err := (MainWindow{
		AssignTo: &mw,
		Title:    "构建 Cradle 应用",
		// 96DPI 基准尺寸。manifest 已声明 PerMonitorV2，Walk 会按系统 DPI 自动放大。
		// 高度 700 在 150% DPI 实际 1050，刚好装进 1600 物理高（1067 可视高）。
		// 宽度 720 在 150% DPI 实际 1080，居中即可。
		// 布局：[品牌条 | TabWidget 4 页(stretch) | 操作栏 | 日志区]
		//   - 品牌条/操作栏/日志区固定自然高度
		//   - TabWidget 4 个 TabPage 各承载一个分组，一屏看一页
		//   - 这样无论 DPI 多少，窗口尺寸恒定，控件不被挤压，标题永远可见
		Size:    Size{Width: 720, Height: 700},
		MinSize: Size{Width: 680, Height: 620},
		Font:    Font{Family: "Microsoft YaHei UI", PointSize: 10},
		Layout:  VBox{MarginsZero: false, Spacing: 0},
		Children: []Widget{
			// 顶部品牌条
			brandBar(),

			// 中部：Tab 分页表单（stretch=1，吃掉所有剩余空间），一屏看一个分组
			TabWidget{
				StretchFactor: 1,
				Pages: []TabPage{
					{
						Title:  "应用选项",
						Layout: VBox{Margins: Margins{Left: 14, Top: 10, Right: 14, Bottom: 10}, Spacing: 8, Alignment: AlignHNearVCenter},
						Children: []Widget{
							generalGroup(st),
						},
					},
					{
						Title:  "服务设置",
						Layout: VBox{Margins: Margins{Left: 0, Top: 10, Right: 14, Bottom: 10}, Spacing: 8, Alignment: AlignHNearVCenter},
						Children: []Widget{
							serviceGroup(st),
						},
					},
					{
						Title:  "环境变量",
						Layout: VBox{Margins: Margins{Left: 0, Top: 10, Right: 14, Bottom: 10}, Spacing: 8, Alignment: AlignHNearVCenter},
						Children: []Widget{
							envGroup(st),
						},
					},
					{
						Title:  "日志输出",
						Layout: VBox{Margins: Margins{Left: 0, Top: 10, Right: 14, Bottom: 10}, Spacing: 8, Alignment: AlignHNearVCenter},
						Children: []Widget{
							logGroup(st),
						},
					},
				},
			},

			// 底部固定栏：操作 + 日志
			bottomArea(st),
		},
	}).Run(); err != nil {
		walk.MsgBox(nil, "错误", err.Error(), walk.MsgBoxIconError)
		return
	}

	if err := st.loadIntoForm(); err != nil {
		st.appendLog("[INFO] 未加载到 webapp.json: " + err.Error())
	}
}

// brandBar 顶部品牌条：紧凑、视觉锚点。
func brandBar() Widget {
	return Composite{
		Layout: HBox{Margins: Margins{Left: 14, Top: 6, Right: 14, Bottom: 6}, Spacing: 8},
		Children: []Widget{
		Label{
			Text:      "构建 Cradle 应用",
			Font:      Font{Family: "Microsoft YaHei UI", PointSize: 11, Bold: true},
			TextColor: walk.RGB(31, 41, 55), // gray-800
		},
		HSpacer{},
		Label{
			Text:      "Next.js 项目 → Cradle 应用",
				Font:      Font{Family: "Microsoft YaHei UI", PointSize: 9},
				TextColor: walk.RGB(107, 114, 128), // gray-500
			},
		},
	}
}

// bottomArea 底部：操作栏 + 日志区。固定自然高度，由父 VBox 中位于 ScrollView 之后。
func bottomArea(st *appState) Widget {
	return Composite{
		Layout: VBox{Margins: Margins{Left: 14, Top: 0, Right: 14, Bottom: 14}, Spacing: 8},
		Children: []Widget{
			actionsRow(st),
			logPanel(st),
		},
	}
}

// ── 4 个分组 ──

// generalGroup "应用"分组。Label 宽 140（应用页，用户接受现状）。
func generalGroup(st *appState) Widget {
	f := st.form
	const lw = 140
	return Composite{
		StretchFactor: 1,
		Layout:        VBox{Spacing: 5},
		Children: []Widget{
			browseFolderRow(st, lw, &f.projectPath, "Next.js 项目目录", "选择 Next.js 项目目录"),
			labeledField(lw, &f.appName, "应用名"),
			browseFileRow(st, lw, &f.iconFile, "图标", "选择图标文件", "*.ico"),
			shortFieldPair(lw, &f.trayTitle, "托盘标题", &f.trayTip, "托盘提示"),
			browseFolderRow(st, lw, &f.distDir, "Cradle 应用输出目录", "选择 Cradle 应用输出目录"),
		},
	}
}

// serviceGroup "服务"分组。Label 宽 80，比应用页靠左。
func serviceGroup(st *appState) Widget {
	f := st.form
	const lw = 80
	return Composite{
		StretchFactor: 1,
		Layout:        VBox{Spacing: 5, MarginsZero: true},
		Children: []Widget{
			shortFieldPair(lw, &f.serviceID, "服务 ID", &f.serviceName, "服务名"),
			labeledField(lw, &f.serviceDesc, "服务描述"),
			shortFieldPair(lw, &f.serviceExeName, "服务可执行名", &f.port, "端口"),
		},
	}
}

// envGroup "环境"分组。Label 宽 80，比应用页靠左。
func envGroup(st *appState) Widget {
	f := st.form
	const lw = 80
	return Composite{
		StretchFactor: 1,
		Layout:        VBox{Spacing: 5, MarginsZero: true},
		Children: []Widget{
			browseFileRow(st, lw, &f.nodePath, "Node 环境", "选择 Node.js 可执行文件", "*.exe"),
			browseFileRow(st, lw, &f.trayZip, "托盘 zip", "选择托盘 zip（含托盘 exe）", "*.zip"),
		},
	}
}

// logGroup "日志"分组。Label 宽 80，比应用页靠左。
// labeledCombo 外层用 HBox{HSpacer 14 + Grid} 让整行右移 14 像素，与"大小阈值" Label 起点对齐。
func logGroup(st *appState) Widget {
	f := st.form
	f.logMode = new(walk.ComboBox)
	const lw = 80
	return Composite{
		StretchFactor: 1,
		Layout:        VBox{Spacing: 5, MarginsZero: true, Alignment: AlignHNearVNear},
		Children: []Widget{
			Composite{
				StretchFactor: 1,
				Layout:        HBox{Spacing: 0, MarginsZero: true},
				Children: []Widget{
					HSpacer{Size: 14},
					Composite{
						StretchFactor: 1,
						Layout:        Grid{Columns: 2, Spacing: 8, MarginsZero: true},
						Children: []Widget{
							Label{
								Text:          "模式",
								MinSize:       Size{Width: lw, Height: 0},
								MaxSize:       Size{Width: lw, Height: 0},
								TextAlignment: AlignFar,
							},
							ComboBox{
								AssignTo:      &f.logMode,
								Model:         []string{"roll-by-size", "none"},
								CurrentIndex:  0,
								StretchFactor: 1,
							},
						},
					},
				},
			},
			shortFieldPair(lw, &f.logThreshold, "大小阈值 (KB)", &f.logKeep, "保留份数"),
		},
	}
}

// ── 行内组件工厂 ──

// labeledField "标签 + 输入框"行：标签固定 labelWidth 宽右对齐，输入框 stretch 占满剩余。
func labeledField(labelWidth int, e **walk.LineEdit, label string) Widget {
	return Composite{
		Layout: HBox{Spacing: 8},
		Children: []Widget{
			Label{
				Text:          label,
				MinSize:       Size{Width: labelWidth, Height: 0},
				MaxSize:       Size{Width: labelWidth, Height: 0},
				TextAlignment: AlignFar,
			},
			LineEdit{AssignTo: e, StretchFactor: 1},
		},
	}
}

// shortFieldPair "标签+输入 标签+输入"并排行：用 Grid{Columns:2} 让两个短字段各占半行。
// 改用 Grid 而非 HBox 是因为 HBox stretch 在 Composite 子项上不可靠——Grid 的
// ColumnStretchFactor 才是 Walk 里真正可控的等分两列机制。
// Label 宽度与单列行一致（labelWidth），保证双列行的输入框起点与单列行对齐。
// MarginsZero: true 禁用 Grid 默认 9 margins（与单列行 HBox 无 margins 对齐）。
func shortFieldPair(labelWidth int, e1 **walk.LineEdit, label1 string, e2 **walk.LineEdit, label2 string) Widget {
	sf1 := shortField(labelWidth, e1, label1)
	sf2 := shortField(labelWidth, e2, label2)
	if c, ok := sf1.(Composite); ok {
		c.StretchFactor = 1
		sf1 = c
	}
	if c, ok := sf2.(Composite); ok {
		c.StretchFactor = 1
		sf2 = c
	}
	return Composite{
		Layout: Grid{Columns: 2, Spacing: 16, MarginsZero: true},
		Children: []Widget{
			sf1,
			sf2,
		},
	}
}

// shortField 并排内的单列：标签固定 labelWidth 宽右对齐（与单列行 Label 等宽 + Spacing 8，
// 保证双列行内 LineEdit 起点与单列行完全一致）+ 输入框 stretch 占满。
func shortField(labelWidth int, e **walk.LineEdit, label string) Widget {
	return Composite{
		Layout: HBox{Spacing: 8},
		Children: []Widget{
			Label{
				Text:          label,
				MinSize:       Size{Width: labelWidth, Height: 0},
				MaxSize:       Size{Width: labelWidth, Height: 0},
				TextAlignment: AlignFar,
			},
			LineEdit{AssignTo: e, StretchFactor: 1},
		},
	}
}

// browseFolderRow "标签 + 输入框 + 浏览…"（目录）行。
func browseFolderRow(st *appState, labelWidth int, e **walk.LineEdit, label, title string) Widget {
	return Composite{
		Layout: HBox{Spacing: 8},
		Children: []Widget{
			Label{
				Text:          label,
				MinSize:       Size{Width: labelWidth, Height: 0},
				MaxSize:       Size{Width: labelWidth, Height: 0},
				TextAlignment: AlignFar,
			},
			LineEdit{AssignTo: e, StretchFactor: 1},
			PushButton{
				Text:    "浏览…",
				MinSize: Size{Width: 64, Height: 0},
				MaxSize: Size{Width: 64, Height: 0},
				OnClicked: func() { st.pickFolder(*e, title) },
			},
		},
	}
}

// browseFileRow "标签 + 输入框 + 浏览…"（文件）行。
func browseFileRow(st *appState, labelWidth int, e **walk.LineEdit, label, title, filter string) Widget {
	return Composite{
		Layout: HBox{Spacing: 8},
		Children: []Widget{
			Label{
				Text:          label,
				MinSize:       Size{Width: labelWidth, Height: 0},
				MaxSize:       Size{Width: labelWidth, Height: 0},
				TextAlignment: AlignFar,
			},
			LineEdit{AssignTo: e, StretchFactor: 1},
			PushButton{
				Text:    "浏览…",
				MinSize: Size{Width: 64, Height: 0},
				MaxSize: Size{Width: 64, Height: 0},
				OnClicked: func() { st.pickFile(*e, title, filter) },
			},
		},
	}
}

// labeledCombo "标签 + 下拉框"行。用 Grid{Columns:2} 让 Label 占列 0（固定 labelWidth），
// ComboBox 占列 1（stretch=1 自动占满剩余）。Grid 比 HBox 在 stretch 嵌套下更可控。
func labeledCombo(labelWidth int, c **walk.ComboBox, label string, model []string) Widget {
	return Composite{
		StretchFactor: 1,
		Layout:        Grid{Columns: 2, Spacing: 8, MarginsZero: true},
		Children: []Widget{
			Label{
				Text:          label,
				MinSize:       Size{Width: labelWidth, Height: 0},
				MaxSize:       Size{Width: labelWidth, Height: 0},
				TextAlignment: AlignFar,
			},
			ComboBox{
				AssignTo:      c,
				Model:         model,
				CurrentIndex:  0,
				StretchFactor: 1,
			},
		},
	}
}

// ── 操作栏 + 日志 ──

// actionsRow 操作按钮行：左=次要动作，右=主动作「开始构建」。
func actionsRow(st *appState) Widget {
	f := st.form
	f.loadBtn = new(walk.PushButton)
	f.saveBtn = new(walk.PushButton)
	f.buildBtn = new(walk.PushButton)
	return Composite{
		Layout: HBox{Spacing: 8},
		Children: []Widget{
			PushButton{
				AssignTo: &f.loadBtn,
				Text:     "读取配置",
				MinSize:  Size{Width: 88, Height: 28},
				OnClicked: func() {
					if err := st.loadIntoForm(); err != nil {
						walk.MsgBox(st.win, "错误", err.Error(), walk.MsgBoxIconError)
					} else {
						st.appendLog("[OK] 已从 webapp.json 读取配置。")
					}
				},
			},
			PushButton{
				AssignTo: &f.saveBtn,
				Text:     "保存配置",
				MinSize:  Size{Width: 88, Height: 28},
				OnClicked: func() {
					if err := st.saveFromForm(); err != nil {
						walk.MsgBox(st.win, "错误", err.Error(), walk.MsgBoxIconError)
					} else {
						st.appendLog("[OK] 配置已保存到 webapp.json。")
					}
				},
			},
			HSpacer{},
			PushButton{
				AssignTo: &f.buildBtn,
				Text:     "开始构建",
				MinSize:  Size{Width: 120, Height: 28},
				Font:     Font{Family: "Microsoft YaHei UI", PointSize: 10, Bold: true},
				OnClicked: func() { st.handleBuild() },
			},
		},
	}
}

// logPanel 日志面板。Composite 整体在父 VBox 中 StretchFactor=1，
// 这样窗口扩大时日志区优先扩张，表单不会因空间大而拉得稀散。
func logPanel(st *appState) Widget {
	f := st.form
	f.logArea = new(walk.TextEdit)
	return Composite{
		Layout: VBox{Spacing: 4},
		// StretchFactor 在 Composite 自身的 widget 字段上设置（Composite 没有此字段，
		// 改在外层 by 给本 Composite 加 StretchFactor: 1 见 main() 调用处）。
		Children: []Widget{
			Label{
				Text:      "构建日志",
				Font:      Font{Family: "Microsoft YaHei UI", PointSize: 9, Bold: true},
				TextColor: walk.RGB(75, 85, 99), // gray-600
			},
			TextEdit{
				AssignTo: &f.logArea,
				ReadOnly: true,
				VScroll:  true,
				MinSize:  Size{Width: 0, Height: 80},
				Font:     Font{Family: "Consolas", PointSize: 9},
			},
		},
	}
}

// ── 配置双向绑定 ──

func (st *appState) loadIntoForm() error {
	cfg, err := packager.LoadConfig(packager.ResolveRepoPaths(st.rootDir).ConfigPath)
	if err != nil {
		return err
	}
	st.cfg = cfg
	f := st.form
	f.projectPath.SetText(cfg.ProjectPath)
	f.appName.SetText(cfg.AppName)
	f.serviceID.SetText(cfg.ServiceID)
	f.serviceName.SetText(cfg.ServiceName)
	f.serviceDesc.SetText(cfg.ServiceDesc)
	f.port.SetText(strconv.Itoa(cfg.Port))
	f.serviceExeName.SetText(cfg.ServiceExeName)
	f.trayTitle.SetText(cfg.TrayTitle)
	f.trayTip.SetText(cfg.TrayTooltip)
	f.nodePath.SetText(cfg.NodePath)
	f.trayZip.SetText(cfg.TrayZip)
	f.iconFile.SetText(cfg.IconFile)
	f.distDir.SetText(packager.ResolveRepoPaths(st.rootDir).DistDir)
	for i, m := range f.logMode.Model().([]string) {
		if m == cfg.LogMode {
			f.logMode.SetCurrentIndex(i)
			break
		}
	}
	if cfg.LogThreshold > 0 {
		f.logThreshold.SetText(strconv.Itoa(cfg.LogThreshold))
	}
	if cfg.LogKeep > 0 {
		f.logKeep.SetText(strconv.Itoa(cfg.LogKeep))
	}
	return nil
}

func (st *appState) collectFromForm() {
	if st.cfg == nil {
		st.cfg = &packager.WebConfig{}
	}
	cfg := st.cfg
	f := st.form
	cfg.ProjectPath = strings.TrimSpace(f.projectPath.Text())
	cfg.AppName = strings.TrimSpace(f.appName.Text())
	cfg.ServiceID = strings.TrimSpace(f.serviceID.Text())
	cfg.ServiceName = strings.TrimSpace(f.serviceName.Text())
	cfg.ServiceDesc = strings.TrimSpace(f.serviceDesc.Text())
	cfg.Port = atoiDefault(f.port.Text(), 0)
	cfg.ServiceExeName = strings.TrimSpace(f.serviceExeName.Text())
	cfg.TrayTitle = strings.TrimSpace(f.trayTitle.Text())
	cfg.TrayTooltip = strings.TrimSpace(f.trayTip.Text())
	cfg.NodePath = strings.TrimSpace(f.nodePath.Text())
	cfg.TrayZip = strings.TrimSpace(f.trayZip.Text())
	cfg.IconFile = strings.TrimSpace(f.iconFile.Text())
	cfg.LogMode = "roll-by-size"
	if f.logMode != nil {
		if idx := f.logMode.CurrentIndex(); idx >= 0 {
			if model, ok := f.logMode.Model().([]string); ok && idx < len(model) {
				cfg.LogMode = model[idx]
			}
		}
	}
	if cfg.LogMode == "none" {
		cfg.Log = &packager.LogCfg{Mode: "none"}
	} else {
		cfg.Log = &packager.LogCfg{
			Mode:          "roll-by-size",
			SizeThreshold: atoiDefault(f.logThreshold.Text(), 10240),
			KeepFiles:     atoiDefault(f.logKeep.Text(), 8),
		}
	}
}

func (st *appState) saveFromForm() error {
	st.collectFromForm()
	return packager.SaveConfig(st.cfg, filepath.Join(st.rootDir, "webapp.json"))
}

func atoiDefault(s string, def int) int {
	s = strings.TrimSpace(s)
	if s == "" {
		return def
	}
	v, err := strconv.Atoi(s)
	if err != nil || v <= 0 {
		return def
	}
	return v
}

// ── 目录/文件选择 ──

func (st *appState) pickFolder(entry *walk.LineEdit, title string) {
	dlg := new(walk.FileDialog)
	dlg.Title = title
	if ok, err := dlg.ShowBrowseFolder(st.win); err == nil && ok {
		entry.SetText(dlg.FilePath)
	}
}

func (st *appState) pickFile(entry *walk.LineEdit, title, filter string) {
	dlg := new(walk.FileDialog)
	dlg.Title = title
	if filter != "" {
		dlg.Filter = filter + "|" + filter
	} else {
		dlg.Filter = "All Files (*.*)|*.*"
	}
	if ok, err := dlg.ShowOpen(st.win); err == nil && ok {
		entry.SetText(dlg.FilePath)
	}
}

// ── 后台打包 ──

func (st *appState) handleBuild() {
	defer func() {
		if r := recover(); r != nil {
			buf := make([]byte, 8192)
			n := runtime.Stack(buf, false)
			st.appendLog("[PANIC-BUILD] " + fmt.Sprint(r))
			st.appendLog(string(buf[:n]))
			walk.MsgBox(st.win, "构建异常", fmt.Sprintf("触发构建时发生异常：\n%v\n\n详情见日志区。", r), walk.MsgBoxIconError)
		}
	}()
	if st.busy {
		walk.MsgBox(st.win, "提示", "构建正在进行中，请稍候。", walk.MsgBoxIconInformation)
		return
	}
	// 打开打包日志文件，便于崩溃后定位崩溃点。
	if st.logFile != nil {
		_ = st.logFile.Close()
		st.logFile = nil
	}
	if f, err := os.Create("build-debug.log"); err == nil {
		st.logFile = f
		_, _ = f.WriteString("=== build start ===\n")
	}
	st.collectFromForm()
	cfg := st.cfg
	if cfg.ProjectPath == "" {
		walk.MsgBox(st.win, "错误", "请先选择有效的项目目录。", walk.MsgBoxIconError)
		return
	}
	if cfg.AppName == "" || cfg.ServiceExeName == "" {
		walk.MsgBox(st.win, "错误", "应用名称与服务可执行名不能为空。", walk.MsgBoxIconError)
		return
	}

	st.form.logArea.SetText("")
	st.busy = true
	st.form.buildBtn.SetEnabled(false)

	opts := packager.PackageOptions{RootDir: st.rootDir}
	if d := strings.TrimSpace(st.form.distDir.Text()); d != "" {
		opts.DistDir = d
	}

	// 同步执行打包（去掉 goroutine + Synchronize）。
	// walk 的 Synchronize 在打包 goroutine 里调用会触发 C 崩溃（日志停在 Package returned 后、enter Synchronize 前），
	// 改为在主线程同步执行可完全避免跨线程问题。UI 打包期间会卡住，但能实时显示日志且不崩溃。
	// 打包后再恢复按钮并刷新日志区（均在主线程，安全）。
	_, err := packager.Package(cfg, opts, st.logf)
	st.busy = false
	st.form.buildBtn.SetEnabled(true)
	if err != nil {
		st.appendLog("[ERROR] 构建失败: " + err.Error())
	} else {
		st.appendLog("[OK] 构建完成！分发包已生成到：" + strings.TrimSpace(st.form.distDir.Text()))
	}
}

func (st *appState) logf(format string, args ...any) {
	line := format
	if len(args) > 0 {
		line = fmt.Sprintf(format, args...)
	}
	// 同步打包在主线程，直接刷新 UI（不跨线程）。
	// Windows 下 Edit 控件换行必须用 \r\n（仅 \n 不换行）。
	st.form.logArea.AppendText(line + "\r\n")
}

func (st *appState) appendLog(line string) {
	st.form.logArea.AppendText(line + "\r\n")
}
