# Chamiko Cradle

一个通用的 **Windows 打包与运行框架**：把你自己的 **Next.js standalone 应用**一键打包成**常驻后台的 Windows 服务**，并配上一套轻量的系统托盘管理界面——让最终用户「双击即装、装完即用、后台常驻、开机自启」，像用一款真正的桌面软件一样，完全不用碰终端和命令行。

> 名字由来：它像一个"摇篮"，承载（托管）你的 web 应用，同时负责管理服务的生命周期与配置。

**最核心的一点**：打包全程提供一套 **Windows 原生图形化构建工具（GUI）**，点一点、填一填就能把 Next 项目变成可分发的软件，**完全不需要手敲命令行**。命令行只是给进阶用户/自动化脚本准备的备选方案（见文末）。

---

## 目录

- [它是什么](#它是什么)
- [核心能力](#核心能力)
- [快速开始：用 GUI 构建你的应用（推荐）](#快速开始用-gui-构建你的应用推荐)
  - [1. 获取并运行图形化打包器](#1-获取并运行图形化打包器)
  - [2. 认识打包器界面](#2-认识打包器界面)
  - [3. 完整构建流程](#3-完整构建流程)
- [构建产物（dist/）说明](#构建产物dist说明)
- [最终用户怎么使用（目标机器上）](#最终用户怎么使用目标机器上)
- [配置分层（重要）](#配置分层重要)
- [webapp.json 字段说明（GUI 字段对应关系）](#webappjson-字段说明gui-字段对应关系)
- [命令行构建（备选方案）](#命令行构建备选方案)
- [目录结构](#目录结构)
- [关键机制](#关键机制)
- [开源协议](#开源协议)

---

## 它是什么

对最终用户来说，拿到手的是一个**完整可运行的软件**（例如 `MyApp.exe`）：

- **双击即安装**成 Windows 服务，立刻开始运行；
- **常驻后台**，浏览器打开即用，无需手动开终端、跑命令；
- **开机自动启动**，就像装了一款真正的桌面软件；
- **系统托盘**提供便捷管理入口：打开应用、启动 / 停止服务、切换开机自启、打开应用数据目录、退出。

它和具体的 web 应用**完全解耦**——任何 Next.js 应用（只要配置了 `output: 'standalone'`）都可以用本框架打包成属于你自己的那个软件。开发者要做的只有一件事：**选好项目目录，点一下「开始构建」**。

## 核心能力

- **后台服务化**：把 web 应用封装为 Windows 服务，常驻运行、开机自启、异常自动重启。
- **服务管理**：安装 / 启动 / 停止服务、切换开机自启，托盘一键完成。
- **图形化构建**：原生 Windows GUI 打包器，可视化配置 + 一键打包 + 实时日志，不依赖任何命令。
- **配置中心**：应用名称、端口、日志目录、Web 入口、服务命名，全部由 `webapp.json`（GUI 可视化编辑）集中管理，改配置无需改任何代码。
- **配置分层**：开发者改 `webapp.json`（构建期），普通用户只改 ProgramData 里的 `config.json`（`port` / `log`），两者互不干扰，改后重启服务即生效。
- **一键分发**：构建产物是一个自包含的 `dist/` 文件夹，压缩即可发给用户，对方双击即自动完成安装。

---

## 快速开始：用 GUI 构建你的应用（推荐）

### 1. 获取并运行图形化打包器

图形化打包器是一个 **Windows 原生 GUI 程序**（基于 `lxn/walk` 声明式构建，使用系统原生控件，`CGO_ENABLED=0` 静态编译，产物体积小），在 **GitHub Release** 的「图形化版」中提供**编译好的 `Packager.exe`**：

1. 到本仓库的 **Releases** 页，下载 **图形化版**（`Packager.exe`）。
2. **直接双击 `Packager.exe`** 即可启动，**无需安装 Go、无需编译、无需任何命令**。

> GUI 会依据系统 DPI 自动放大（PerMonitorV2），界面清晰不模糊。

#### （可选）从源码自己编译

如果你下载的不是预编译版，或想从源码自己编译图形化打包器，源码在 `src/packager/`：

```powershell
cd src/packager
go build -ldflags="-s -w -H windowsgui" -o Packager.exe .
```

> 此方式需要本机装有 **Go 工具链**（打包托盘 exe 本来就需要 Go）。首次编译会自动拉取依赖（`go mod tidy`），稍等片刻即可。

### 2. 认识打包器界面

打包器是**单窗口**设计，自上而下依次是：

```
┌──────────────────────────────────────────────┐
│ 构建 Cradle 应用       Next.js 项目 → Cradle 应用 │  ← 顶部品牌条
├──────────────────────────────────────────────┤
│  [应用选项] [服务设置] [环境变量] [日志输出]        │  ← 4 个 Tab 页
│                                              │
│  （当前页的表单字段，见下表）                    │
├──────────────────────────────────────────────┤
│  [读取配置] [保存配置]                    [开始构建] │  ← 操作按钮栏
│  ───────────────────────────────             │
│  构建日志（只读，实时滚动，等宽字体）             │  ← 日志区
└──────────────────────────────────────────────┘
```

**四个 Tab 页的字段说明：**

| Tab 页 | 字段 | 说明 |
|--------|------|------|
| **应用选项** | Next.js 项目目录 | 你的 Next.js 项目根目录（必须配置了 `output: 'standalone'`）。通过「浏览…」选择 |
| | 应用名 | 决定入口可执行文件名，如 `MyApp` → 生成 `MyApp.exe` |
| | 图标 | 托盘图标文件（`.ico`），通过「浏览…」选择 |
| | 托盘标题 | 托盘图标悬浮时显示的标题 |
| | 托盘提示 | 托盘图标悬浮时显示的提示文字 |
| | Cradle 应用输出目录 | 分发包输出目录，默认仓库根下的 `dist/`，可改 |
| **服务设置** | 服务 ID | Windows 服务内部 ID（唯一） |
| | 服务名 | Windows 服务显示名 |
| | 服务描述 | 服务的描述文字 |
| | 服务可执行名 | 服务引擎的可执行文件名（与入口 exe 区分，默认 `应用名Service.exe`） |
| | 端口 | 服务监听的 HTTP 端口 |
| **环境变量** | Node 环境 | Node.js 可执行文件路径（可选，留空用系统 PATH 的 node），通过「浏览…」选择 `.exe` |
| | Go 环境 | Go 工具链 bin 目录（可选，留空用系统 PATH 的 go），通过「浏览…」选择目录 |
| **日志输出** | 模式 | 日志轮转模式：`roll-by-size`（按大小轮转，默认）/ `none`（关闭日志） |
| | 大小阈值 (KB) | 单文件滚动阈值，单位 KB（如 `2048` = 2MB；默认 `10240` = 10MB） |
| | 保留份数 | 保留的滚动文件份数（默认 `8`） |

> 所有"目录 / 文件"类字段都带「浏览…」按钮，弹出系统原生选择框，不用手敲路径。

### 3. 完整构建流程

打开打包器后，按下面步骤操作即可：

1. **读取配置**：点左上角「读取配置」，自动从仓库根的 `webapp.json` 载入上次保存的配置（首次使用可跳过，直接手填）。
2. **填写字段**：按需在四个 Tab 页里填好你的应用信息（最重要的三项：**项目目录、应用名、服务可执行名**）。
3. **保存配置**（可选）：点「保存配置」，把当前界面内容写回 `webapp.json`，下次直接「读取配置」即可复用。
4. **开始构建**：点右下角主按钮「开始构建」，下方**构建日志**区会实时滚动显示完整的 8 步构建过程与结果。

**构建的 8 个步骤**（日志区会依次显示，全程自动，无需干预）：

```
[1/8] 清理并重建 dist/ 目录
[2/8] 编译 Go 托盘管理程序（自动嵌入图标与清单，自动 rsrc）
[3/8] 检查 standalone 产物，缺失则自动执行 npm run build
[4/8] 把 standalone 平铺展开组装进 dist/（server.js / node_modules / .next）
[5/8] 拷贝静态资源（.next/static 与项目 public/，存在才拷）
[6/8] 拷贝 node.exe 运行时
[7/8] 拷贝服务引擎模板 + LICENSE，生成加密身份文件 app.dat 并追加密钥到入口 exe
[8/8] 清理无用产物 + 校验关键文件完整性
```

构建完成后，日志区末尾会显示 `Distribution Package Ready!`，并告诉你分发包的存放位置（默认 `dist/`）。

> **GUI 与命令行共用同一套打包核心**（`internal/packager`），行为完全一致，不存在"GUI 打包和命令行打包结果不同"的问题。GUI 打包时界面会短暂等待（同步执行以保证日志实时显示且不崩溃），完成后按钮自动恢复。

---

## 构建产物（dist/）说明

构建完成后，`dist/` 是一个**自包含的分发包**，结构大致如下：

```
dist/
├─ CradleApp.exe                  # Cradle 应用入口（管理程序）
├─ app.dat                      # 出厂身份文件（明文仅加密 key，port/log 已加密）
├─ LICENSE                      # MIT 许可证 + 第三方声明
└─ data/
   ├─ node.exe                  # Node.js 运行时（默认包含，分发给装有 Node 环境的机器可以忽略）
   ├─ CradleAppService.exe            # 服务引擎可执行文件（Windows Service Wrapper）
   ├─ modules/                  # standalone 产生的 node_modules
   └─ web/                      # 封装的 Next.js 产物
      ├─ server.js              # 服务入口
      ├─ package.json
      ├─ .next/
      └─ public/                # 项目 public 目录（不存在则忽略）
```

把 `dist/` 整个压缩成 zip 发给最终用户即可。**用户双击 `TestQWQ.exe` 就能自动安装并启动服务**，无需任何其它操作。

---

## 最终用户怎么使用（目标机器上）

1. **安装**：双击可执行文件（如 `MyApp.exe`，名字由「应用名」决定），首次运行会自动安装 Windows 服务并启动，应用开始提供服务（会弹一次 UAC 确认提权）。
2. **管理程序**：右键任务栏的 Cradle 程序图标以打开菜单：
   - **打开 `应用名`**：在浏览器打开应用。
   - **启动服务 / 停止服务**：手动控制服务运行状态。
   - **开机自启**：开关——同时控制"服务开机自动启动"与"托盘开机自动出现"，始终保持一致。
   - **隐藏图标**：仅隐藏任务栏的管理程序图标，服务仍保留开机自启，但任务栏的图标不会显示。
   - **打开应用数据目录**：用资源管理器打开应用数据目录（`config.json`、`logs/` 日志、`service/` 服务配置都在里面）。直接打开目录**无需提权**，是否编辑某个文件、是否给自己加写权限由用户自己决定。
   - **退出 `应用名`**：停止服务并退出托盘（不影响已设置的开机自启）。

> 普通用户基本只需要双击一次 + 用托盘开关，**不需要接触任何配置和命令**。

---

## 配置分层（重要）

Chamiko Cradle 把配置分成三层，清晰区分"构建期 / 程序目录身份 / 接收方运行期"：

| 层级 | 文件 | 谁改 | 用途 |
|------|------|------|------|
| ① 构建期 | 仓库根 `webapp.json` | **开发者** | 完整配置（含 `projectPath` / `nodePath` / `goPath` 等构建字段），GUI 可视化编辑 |
| ② 出厂配置文件 | `dist/app.dat` | **Cradle 构建工具** | 应用身份与出厂默认参数，全部**加密**在 `key` 字段（明文仅 `key`）；托盘据此定位 ProgramData 目录并播种 config.json |
| ③ 应用配置文件 | `C:\ProgramData\CradleApps\<应用名>\config.json` | **普通用户** | 权威配置，只含用户可改的 **`port` + `log`** |

**关键点：**

- **普通用户只碰 ③**，且只能改 `port`（端口）和 `log`（日志轮转的 `mode` / `sizeThreshold` / `keepFiles`）。改完通过托盘**停止服务再启动服务**（或重新"安装/修复"）即生效——服务启动时会自动用最新配置重新生成 `service.xml`，**无需重新打包**。
- 服务名、服务描述、托盘标题、托盘提示、日志路径等**出厂默认值**不写入 `config.json`，由程序从程序目录只读的 `app.dat` 读取，接收方无需关心，也无法修改。
- 程序安装目录（甚至可装在 `C:\Program Files`）运行时**零写入、只读**，可变数据全部落在 ProgramData。
- 应用自身的**数据目录由被托管应用自己实现**，Chamiko Cradle 不介入、不创建、不授权。

---

## webapp.json 字段说明（GUI 字段对应关系）

下表是仓库根 `webapp.json` 的全部字段。**在 GUI 里通过四个 Tab 页即可直接编辑这些字段**（下表中对应 Tab 页即 GUI 中的位置）：

| 字段 | GUI 位置 | 说明 | 示例（通用默认） |
|------|----------|------|------|
| `appName` | 应用选项 · 应用名 | 应用显示名（决定入口可执行文件名） | `CradleApp` |
| `serviceId` | 服务设置 · 服务 ID | Windows 服务内部 ID | `CradleAppService` |
| `serviceName` | 服务设置 · 服务名 | Windows 服务显示名 | `CradleApp` |
| `serviceDescription` | 服务设置 · 服务描述 | 服务描述 | `CradleApp - A hosted web application service` |
| `port` | 服务设置 · 端口 | 服务监听端口 | `3000` |
| `log` | 日志输出 | 日志轮转配置（`mode` / `sizeThreshold` / `keepFiles`） | 见下方 |
| `logPath` | （不在 GUI） | 可选：自定义服务日志目录，留空用 `C:\ProgramData\CradleApps\<appName>\logs` | `""` |
| `serviceExeName` | 服务设置 · 服务可执行名 | 服务引擎可执行文件名（与入口 exe 区分） | `CradleAppService.exe` |
| `trayTitle` | 应用选项 · 托盘标题 | 托盘图标悬浮标题 | `CradleApp` |
| `trayTooltip` | 应用选项 · 托盘提示 | 托盘图标悬浮提示 | `CradleApp - Hosted Web Application` |
| `iconFile` | 应用选项 · 图标 | 托盘图标文件 | `icon.ico` |
| `projectPath` | 应用选项 · Next.js 项目目录 | 被托管 web 项目目录（构建时据此自动检测/构建） | `C:\path\to\your\app` |
| `nodePath` | 环境变量 · Node 环境 | Node.js 可执行文件路径（可选，留空用系统 PATH） | `""` |
| `goPath` | 环境变量 · Go 环境 | Go 工具链 bin 目录（可选，留空用系统 PATH） | `""` |

**要点说明：**

- **`projectPath`**：指向你的 Next.js 项目根目录。构建时检查其中的 `.next/standalone/server.js`，不存在则自动在该目录 `npm run build`（仅构建、不装依赖），然后把 standalone **平铺展开**成 `dist/`，并补拷 `.next/static` 与项目根 `public/`（存在才拷）。你的 Next.js 项目必须配置 `next.config.js` 里的 `output: 'standalone'`。
- **`log`**（可选）：日志轮转配置块，可在 GUI「日志输出」页直接编辑——
  - `mode`：`roll-by-size`（按大小，默认）或 `none`（关闭日志）；留空默认 `roll-by-size`。
  - `sizeThreshold`：单文件滚动阈值，单位 **KB**（如 `2048` = 2MB）；留空默认 `10240`（10MB）。
  - `keepFiles`：保留的滚动文件份数；留空默认 `8`。
  - 整个 `log` 块可省略（不写即用默认 10MB×8），也可只写想覆盖的字段。
- **`serviceExeName`** 很关键：它是 Cradle 应用服务的可执行文件名。打包时从运行时模板 `x64.exe` 复制改名成它（拷进 `dist/data/`）。对应的服务配置 xml **不在打包时生成**，而是安装服务时由 Cradle 基于合并配置生成到 ProgramData service 目录。
- **`logPath`** 是可选的 Cradle 应用服务日志目录，用于自定义服务日志存放位置；留空则用默认位置 `C:\ProgramData\CradleApps\<appName>\logs`。服务**直接以 standalone 的 `server.js` 为入口**，因此 Next.js 的正常运行日志（请求日志、启动横幅等）会完整输出到 Cradle 应用服务日志，Cradle 不静音日志。
- **`appName`** 决定生成的可执行文件名——例如 `appName: CradleApp` 会产出 `CradleApp.exe`，用户双击的就是它。

> 仓库自带的 `webapp.json` 是**通用默认值**。要托管你自己的应用，用 GUI 把各字段改成你的应用信息即可，无需改动任何 Go 代码。

---

## 命令行构建（备选方案）

> 如果你有现成的 GUI，绝大多数场景**不需要**命令行。下面这些命令是为**自动化脚本 / 进阶用户 / CI 集成**准备的备选手段。
>
> **命令行版不单独发布**：Release 只提供编译好的图形化版。命令行工具作为仓库源码的一部分，需要时直接按下面命令从源码运行/编译即可。

打包与编译统一用 Go 实现（`tools/package`，仅依赖标准库，不引入第三方库），在 `tools/package` 目录下运行：

```powershell
cd tools/package

# 完整打包：构建托盘 exe、检测/构建 web 产物、组装成可分发的 dist/
go run . dist

# 仅重新编译托盘管理程序到 dist/（不打包 web 应用，适合改托盘代码后的快速迭代）
go run . manager

# 生成纯净托盘模板 cradle.lib（作者侧）：用 assets 目录的 icon.ico + app.manifest
# 编译干净托盘 exe（不带任何项目密钥）→ 组装扁平 zip → 加密成 CRADLE_DLL_ 容器，
# 输出到 assets/cradle.lib，供免 Go 打包（go run . dist）直接复用。
go run . template
```

> **`assets/cradle.lib` 是自定义加密容器，不是标准 zip**：用写死密钥对整个扁平 zip 做
> AES-256-GCM 加密（格式 = `CRADLE_DLL_` + nonce + 密文），Windows 资源管理器 / 7-Zip
> 无法直接打开，**仅供 Cradle 打包流程内部使用**。`go run . dist` 的 `extractTrayExe`
> 会自动探测 `CRADLE_DLL_` magic 解密后解压（也兼容未加密的旧托盘 zip）。如需查看
> 内容，可先把 webapp.json 的 `trayZip` 指到 `assets/cradle.lib` 跑一次 `go run . dist`
> 从解出的 exe 查看，或用本仓库的解密逻辑还原为 zip 后再用标准工具打开。

- `goPath` / `nodePath` 若在 `webapp.json` 中配置则优先使用，否则回退到系统 PATH。
- 需要本机装有 Go 工具链。
- **必须在 `tools/package` 目录下运行**（打包器按当前工作目录定位仓库根）。

---

## 目录结构

```
ChamikoCradle/
├─ src/core/          # 管理程序源码（Go，常驻后台 + 服务管理，纯 Win32 + systray）
├─ src/packager/      # 图形化打包器源码（Go，lxn/walk 原生 GUI）—— 推荐入口；Release 提供编译好的图形化版 Packager.exe
├─ internal/packager/ # 共享打包核心库（Go，仅标准库）：GUI 与命令行共用
├─ tools/package/     # 命令行打包程序（Go，仅标准库）：dist / manager / template 三个子命令（备选）
├─ runtime/           # 公共运行时模板：node.exe + 服务引擎模板
├─ dist/              # 最终分发包（构建命令生成；内含只读身份文件 app.dat）
└─ webapp.json        # 构建期配置：描述被托管 web 应用（不进 dist，GUI 可编辑）
```

---

## 关键机制

- **配置驱动 + 三层分层**：服务名、端口、web 入口、服务命名由仓库根 `webapp.json`（GUI 可视化编辑）驱动，Go 代码无任何硬编码；程序目录只保留最小身份文件 `app.dat`，其**明文仅含一个加密的 `key` 字段**——应用身份与全部出厂默认值（含 `port`/`log`/`logPath`）都用 AES-GCM 加密进 `key`，接收方看不到、也改不了明文（想改配置只能走 config.json）；可配置项以 `C:\ProgramData\CradleApps\<appName>\config.json` 为**权威配置**，首次安装时由托盘从 app.dat 出厂默认播种**仅 `port` 和 `log`**，之后直接编辑它即可。其余出厂默认值（服务名、托盘标题、日志路径等）由程序运行时从 app.dat 读取，**不在 config.json 中**。**数据目录由被托管的 app 自己实现**，Cradle 不创建/授权。
- **服务引擎模板**：`runtime/x64.exe` 是唯一模板，打包时复制改名成 `serviceExeName` 拷进 `dist/data/`；服务配置 xml 在**安装时**由 Cradle 生成到 ProgramData service 目录（非打包时生成）。
- **运行时归本框架所有**：`runtime/node.exe`（约 88MB）和服务引擎由本仓库管理，web 打包**不再携带**它们，避免每次打包都重复带一份。
- **开机自启（整体开关）**：「开机自启」开关同时控制两套机制并保持一致：① 服务 `StartType` 设为 `Automatic`（Windows 开机自动启动服务）；② 托盘 exe 注册到当前用户注册表 `HKCU\...\CurrentVersion\Run`（开机自动出现托盘，带 `--startup` 参数）。关闭时两者一起取消。
  - **双击启动托盘**：托盘会主动确保服务运行（未安装则一次 UAC 完成「安装+启动」；已装未运行则一次 UAC 仅启动），双击场景只弹一次 UAC。
  - **开机自启拉起（`--startup`）**：托盘只显示图标、**不干预服务**——服务已按 Automatic 由 Windows 自动启动，托盘避免多余提权与系统服务管理冲突。
  - **隐藏图标**：只注销托盘自启（下次开机托盘不出现），**保留服务 Automatic**（服务下次开机仍自动启动），当前运行的服务保持运行。
  - **退出**：只停止服务，**保留开机自启设置**（服务保持 Automatic、托盘 Run 键保留），下次开机服务/托盘仍自动启动。
- **路径引用 + 自动构建**：`webapp.json` 的 `projectPath` 指向你的项目，打包命令按需自动 `npm run build`（缺 standalone 时才构建，不装依赖），并把产物平铺成 `dist/`，不把 web 产物复制进本仓库。
- **单实例**：一个 Chamiko Cradle 托管一个 web 应用（一份 `webapp.json` 对应一套配置）。
- **共享打包核心**：GUI 打包器与命令行工具**共用同一套打包核心**（`internal/packager`），行为完全一致，不会漂移。托盘程序 `src/core` 不引用打包核心，产物体积与行为完全不受影响。

---

## 开源协议

Chamiko Cradle 基于 **MIT License** 开源（见仓库根 `LICENSE`），允许自由使用、修改、分发，包括用于闭源商业项目；只需保留版权声明。

项目使用了若干第三方组件，其版权与许可声明均已收录在 `LICENSE` 的 `THIRD-PARTY NOTICES` 中，按 **MIT / BSD** 分组：

- **MIT**：Windows Service Wrapper (WinSW, 服务托管引擎)、govaluate（GUI 打包器的表达式求值依赖）。
- **BSD 3-Clause**：Walk (lxn/walk) 与其底层 lxn/win（GUI 打包器所用）。

分发打包时（`dist/`）会携带该 `LICENSE` 文件，随包一并发布。
