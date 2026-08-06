# ChamikoCradle 项目事实清单

> 本文是 ChamikoCradle 文档写作的**唯一事实基准**。写任何 README / docs 前先核对本文；**文档内容不得与本文冲突**。事实变更时，同时更新本文与对应文档，并同步 `cradle-context/SKILL.md` 阅读清单。
>
> 事实来源：README + docs/（6 篇）+ `.codebuddy/memory/`。凡未在本文列出的「机制细节」一律不写进 quickstart/user-guide 等非技术文档。

## 1. 产品定位

- ChamikoCradle = 通用 Windows 打包与运行框架。
- 把 **Next.js standalone 应用**一键打包成**常驻后台的 Windows 服务**，配系统托盘管理界面。
- 目标效果：最终用户「双击即装、装完即用、后台常驻、开机自启」，不碰终端。
- **开源通用工具**，不绑定 Chamiko 品牌；通用默认名用 `CradleWebApp`。

## 2. 目录结构

```
ChamikoCradle/
├─ src/core/          # 管理程序（托盘，Go，纯 Win32 + systray）
├─ src/packager/      # 图形化打包器（Go，lxn/walk 原生 GUI）—— 推荐入口
├─ internal/packager/ # 共享打包核心库（Go，仅标准库）：GUI 与命令行共用
├─ tools/package/     # 命令行打包程序（dist / manager / buildlib / template）
├─ runtime/           # 7zr.exe（解包复合容器各段）
├─ assets/            # 编译期资源 + 产物：icon.ico、app.manifest、LICENSE、cradle.lib
├─ dist/              # 最终分发包（含身份文件 app.dat）
├─ docs/              # 项目文档
└─ webapp.json        # 构建期配置（不进 dist，GUI 可编辑）
```

## 3. 配置机制（config.md 用）

- 配置驱动 + 三层分层，由仓库根 `webapp.json`（GUI 可视化编辑）驱动，Go 代码无硬编码。
- 运行期权威配置：`C:\ProgramData\CradleApps\<appName>\config.json`。
- **数据目录由被托管的 app 自己实现**，Cradle 不创建 / 不授权。
- 当前实际托管的是 ChamikoFiles 时，配置示例需按示例改回（README 示例是通用示例）。

## 4. 打包 / 服务机制（architecture.md 用）

- 8 步构建流程（GUI 与命令行共用 `internal/packager`，行为一致）。
- 组件从复合容器 `cradle.lib` 解出：托盘 exe、服务引擎 `x64.exe`、`node.exe`。
  - 服务引擎 → `dist/data/<serviceExeName>`
  - node.exe → `dist/data/node.exe`（容器无 node 段时回退系统 node / 用户 nodePath）
  - 托盘 exe → `dist/<appName>.exe`
- **exe 命名区分**：入口 exe = `<appName>.exe`；WinSW 服务可执行文件 = `<appName>Service.exe`，二者必须区分。
- 开机自启（整体开关）控制两套机制：服务 `StartType=Automatic` + 托盘注册 `HKCU\...\CurrentVersion\Run`。
- 服务配置 xml 在**安装时**由 Cradle 生成到 ProgramData，非打包时生成。
- 单实例：一份 webapp.json 对应一套配置，一个 Cradle 托管一个 web 应用。

## 5. 安全机制（security.md 用，其余文档不重复）

- 开源项目：源码、密钥常量均公开。机制定位是**防普通人查看 / 篡改**（混淆层），**不承诺**防有动机逆向。
- **两套独立密钥**：
  - 复合容器密钥：`internal/packager/zipcrypto.go` 写死 `zipKey`（"Chamiko" 填充 32B），加密容器各段。
  - 每包身份密钥：每包随机 32B，追加到入口 exe 尾部（`CRADLE_KEY_` + 32B），加密 `app.dat`。
- **复合容器 `cradle.lib`**：`CRADLE_LIB_` | JSON目录头 | 各段密文（`CRADLE_DLL_` + nonce(12B) + AES-256-GCM）。段1 `cradle` 必用、段2 `node` 可选。
  - 带 node 版 `cradle.lib`（默认）、不带 node 版 `cradle-nonode.lib`（`go run . buildlib --no-node`）。
- **身份文件 `app.dat`**：明文仅一个加密 `key` 字段，含 port/log/logPath/服务名/托盘标题等出厂默认值。
- **完整性校验**：打包时对受保护文件算 SHA-256，生成 `manifest.json` 用每包身份密钥做 HMAC-SHA256 签名；清单伪装成 node_modules 依赖 `data/modules/@chamiko/runtime/`。改动触发校验失败拒启。
- **关键坑**：`stripKeyFromExe` 只剥离「文件最末尾完整密钥块」，不能用 `bytes.LastIndex` 找 magic（会误截 `.rdata` 代码常量）。
- **换图标必须重新打包**：`icon.ico` 纳入校验，重算 manifest。

## 6. 术语表（全项目统一叫法）

| 统一叫法 | 指代 | 不使用 |
|---------|------|--------|
| 托盘（管理程序） | src/core 常驻程序 | 托盘图标、管理程序混用 |
| 图形化打包器 / GUI | src/packager | 打包工具 |
| 复合容器 | assets/cradle.lib | 静态库、lib 包 |
| 身份文件 | dist/app.dat | 身份密钥文件 |
| 每包身份密钥 | exe 尾部随机密钥 | 打包密钥 |
| 分发包 | dist/ 产物 | 安装包 |

## 7. 未来计划与风险

> 完整版见 `docs/roadmap.md`（未来计划与风险专文，面向 owner/维护者）。本节与 roadmap 对应，变化时两处一起更新。

- **推断方向（标注「待确认」，非既定事实）**：分享扩展为文件夹级、容器密钥可配置化、多用户 / 多数据目录、Web UI 管理打包配置。
- **已知风险（事实）**：写死密钥的单点风险（开源即公开）、数据目录依赖被托管 app 自洽、双密钥机制易混淆、完整性校验对换图标不友好、服务需管理员权限、服务可执行文件名与入口 exe 需刻意区分。
