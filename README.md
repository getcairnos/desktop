# 成蹊电脑助手（CairnHelper）

**双击 `dist\CairnHelper.exe` → 网页点「允许连接」→ 全部自动搞定。**

- 零黑框、零驱动、零手动抄 Token、零手改 JSON 的 Windows 单文件系统托盘应用，专为 **成蹊 AI 路由器（Cairn AI Router）** 打造（纯 Go 1.24 标准库单文件交付，已完整落地端网协同中枢与出差漫游护航）。

> **需求与开发文档总库（开发者与架构归档入口）**：  
> 本项目从初版底座到 P1~P4 端网协同中枢及 P5 蓝图的完整产品 PRD、系统架构、双端通信契约与编译测试手册包含以下核心文档：
> - `00_文档总索引与项目全景说明.md`（演进脉络、功能全景矩阵、仓库与产物索引）
> - `01_成蹊电脑助手_产品需求规格说明书(PRD).md`（基础底座 + P1~P5 全量需求、白盒三定律与合规红线）
> - `02_系统架构与客户端核心技术实现文档.md`（模块职责、本地持久化文件、Windows 底层机制与避坑细节）
> - `03_双端通信协议与API接口契约手册.md`（路由器端 24 个接口 + 本地 `127.0.0.1` 面板 / ToolBus / 四位一体 L7 信令接口）
> - `04_编译构建_发布同步与测试运维手册.md`（无黑框 GUI 编译、WMI 热替换、`scp -O` 同步路由器与 39 组单测清单）
> - `05_成蹊电脑助手（端网协同中枢）产品演进规划.md`（P1~P5 完整产品路线图）

---

## 使用方式

| 方式 | 入口文件 | 适用场景与特点 |
| --- | --- | --- |
| **方式一（标准托盘版）** | `dist\CairnHelper.exe`（或 `start-helper.cmd`） | **单文件原生托盘版**：零黑框、内置本机控制面板、局域网自动发现成蹊路由、托盘右键极速切路由/护航模式/体检/AI 诊断 |
| **方式二（纯本地离线时区切换）** | 独立明文 `.bat` / `.ps1` 时区脚本 | **脱离路由器离线使用**：仅需快速切换 Windows 本机时区与区域格式（不连接路由器、不常驻后台）时，可使用独立明文脚本直接调用系统原生 `tzutil` / 区域命令完成切换 |

---

## 方式一（首选推荐）：单文件原生托盘版（`dist\CairnHelper.exe`）

直接双击 **`dist\CairnHelper.exe`** 即可驻留 Windows 右下角系统托盘（纯 Go 原生 Win32 实现，无任何黑框闪现，单实例防多开）：

1. **双击 `dist\CairnHelper.exe`**（首次启动无缓存凭证时会自动在浏览器打开精致的本机控制面板；重复双击也会直接唤醒面板而非多开图标）；
2. 在控制面板或托盘右键点击 **「一键连接成蹊路由器」**，切到打开的成蹊路由器网页（默认 `http://192.168.101.1`）点击顶部弹出的 **「允许连接」**；
3. 接下来一切全自动完成：
   - **托盘指示灯瞬间变绿**：系统托盘图标自动切换为绿灯（未连接/凭证失效自动切回灰灯并弹右下角气泡提示）；
   - **自动缓存凭证**：凭证自动保存到 `%LOCALAPPDATA%\Cairn\pairing.json`，下次开机或重启免配对直接上线；若路由器 Token 变更返回 401，自动切回灰灯并气泡引导重新一键配对；
   - **自动同步本机 AI 客户端 MCP（支持 9 大国内外主流客户端）**：自动检测本机已安装的 **Antigravity**、**Claude Code**、**Claude Desktop**、**Cursor**、**Windsurf**、**Trae（字节）**、**VSCode（Copilot / MCP）**、**Cherry Studio**、**WorkBuddy / CodeBuddy**，仅对真实存在的客户端先备份 `.bak.<时间戳>` 再安全合并写入 `cairn` 条目（VSCode 自动兼容顶层 `servers` 结构；绝不给未安装软件创建空目录，也**绝不删除**原有 `chrome-devtools` 等其他配置）；
   - **通用 MCP 一键复制兜底**：配对后可在控制面板一键点击 **「复制通用 MCP 地址」**（Streamable HTTP URL，适配 Cherry Studio / LobeChat / Dify / WorkBuddy 等任意客户端）或 **「复制通用 MCP JSON」**（标准 `mcpServers.cairn` 片段）；
   - **本机环境一键对齐（国内办公 / 海外标准 / 海外深度）**：按出口地区自动映射全球 IANA → Windows 时区（支持最长前缀匹配），提供「海外标准（同步时区·保中文，避免国产税务/财务软件乱码）」「国内办公（北京时间+中文+GeoID 45）」「海外深度（同步时区+目标地区语言与 GeoID）」三态一键切换；平时普通用户静默驻留托盘，仅切换系统项时按需触发一次 UAC，严格遵守**绝不修改输入法、绝不切换 Wi-Fi 或修改代理路由**两条硬边界；
   - **常驻三端协同哨兵与 P1~P4 端网协同中枢**：
     - **Tool Bus 哨兵**：自动接入路由器 Tool Bus，暴露 `check_network_env`、`flush_dns`、`scan_ai_tools`、`check_proxy_conflict`、`get_env_status`、`sync_env_mode` 6 项白名单能力；
     - **P1 桌面带外触达与白盒审批 + 零黑框 `--mcp-stdio` 桥接**：实时拉取路由器 `desktop-feed` 告警气泡、桌面一键审批与 `snapshot_id` 快照撤回修改；支持按客户端精细化一键无损注入/卸载成蹊 MCP（内置 `--mcp-stdio` 双帧协议零依赖桥接）；
     - **P2 官方 AI 订阅算力协处理器 + 起飞前防裸连安检**：白盒授权成蹊路由器按需借用本机 `Claude Code` / `Codex` / `Gemini CLI` / `Ollama` / `LM Studio` 算力（纯出站长轮询零防火墙弹窗）；监控海外 AI 桌面客户端新启动边沿毫秒级防裸连安检；
     - **P3 免注销多国独立数字身份工作舱 + 多模态截屏三维自愈**：无需改系统时区或注销 Windows，即可并排启动独立时区（`TZ`）+ 独立语言（`--lang`）+ 独立 Profile + 本地锁线隧道指定路由器海外静态 IP 的纯净浏览器舱；支持 `Ctrl+V` 粘贴报错截图一键三维排障与域名加白自愈；
     - **P4 零虚拟网卡按电脑软件分流 + AI 纯净度被动体检 + 随身成蹊漫游守护**：纯 Win32 `iphlpapi.dll` `<1ms` 透视本机外联进程并在路由器侧按软件精准分流；只读被动检测各海外线路 AI 纯净度评分（零绕过验证码操作）并开放本地 `POST /api/quartet/l7-signal` 四位一体信令桥；实时感知离家漫游防裸连状态；
   - **内置本机控制面板**：仅监听 `127.0.0.1:<随机空闲端口>`（暗黑/亮色自适应、单行紧凑零横向滚动条、零外网依赖），支持全功能白盒操控与开机自启开关。

### Windows 10 / 11 首次运行安全提示与防火墙放行（图文指引）

由于 `CairnHelper.exe` 为自编译单文件程序（尚未购买商业 EV 代码签名证书），在 Windows 10 / 11 上首次双击运行时，系统会弹出 **SmartScreen 保护** 与 **Windows Defender 防火墙** 提示，按下面 3 步放行即可（仅首次需要，之后不会再弹）：

1. **第一步：出现「Windows 已保护你的电脑」蓝色窗口时，点击左上角「更多信息」**

   ![Windows Defender SmartScreen 提示 - 点击更多信息](docs/images/win10-smartscreen-step1.png)

2. **第二步：展开应用详情（确认应用为 `CairnHelper.exe`）后，点击右下角「仍要运行」**

   ![Windows Defender SmartScreen 详情 - 点击仍要运行](docs/images/win10-smartscreen-step2.png)

3. **第三步：首次弹出「Windows 安全中心警报」防火墙提示时**
   - Windows 10 / 11 默认常把新 Wi-Fi、手机热点甚至公司网线归类为「公用网络」，**建议同时勾选「专用网络」和「公用网络」两项**，避免外出或切换网络时被防火墙拦截（控制面板与漫游入口仅监听 `127.0.0.1`，共享端口强制校验高强度随机 Token，安全无忧）；
   - 点击右下角 **「允许访问(A)」**。

   ![Windows Defender 防火墙警报 - 勾选专用网络并点击允许访问](docs/images/win10-firewall-step3.png)

### 托盘右键菜单一览
- 状态行（实时显示当前连接状态与版本号）
- **打开成蹊电脑助手面板**（也可直接双击托盘图标）
- **打开 AI 诊断**（直达控制面板并展开 AI 诊断抽屉）
- **一键全链路体检**（异步全链路体检并弹气泡结论 + `CRND-*` 诊断码）
- **切换路由器**（绑定多台路由器时展示，一键切换目标路由器）
- **护航模式：AI 专注护航 / 全海外回连**（一键切换并实时生效）
- **防抢跑护航服务开关**
- **一键连接成蹊路由器**（Mode A 网页弹窗审批）
- **同步本机 AI 工具 MCP**
- **对齐海外标准环境（同步时区·保中文）**
- **切回国内办公环境（北京时间+中文）**
- **对齐海外深度环境（同步时区+英文）**
- **桌面弹窗免打扰**
- **开机自动启动**（安全读写 `HKCU\Software\Microsoft\Windows\CurrentVersion\Run` 的 `CairnHelper` 项）
- **打开成蹊路由器后台（`http://192.168.101.1`）**
- **退出**

### 非侵入命令行自检开关（不弹托盘、不改本机配置）

```powershell
# 打印版本号
.\dist\CairnHelper.exe --version | Out-String

# 纯只读执行本机网络体检并输出 JSON
.\dist\CairnHelper.exe --doctor-json | Out-String

# 纯只读查询本机环境（时区/区域格式/GeoID/系统显示语言回读/出口推荐时区及一致性）并输出 JSON
.\dist\CairnHelper.exe --env-status-json | Out-String

# 作为主流 AI 客户端的标准 MCP stdio 零黑框桥接器运行（由一键注入的客户端配置自动拉起）
.\dist\CairnHelper.exe --mcp-stdio

# 指定自定义路由器地址启动
.\dist\CairnHelper.exe --router-ip 192.168.101.1 --router-port 80
```

---

## 安全提示与杀软误报说明（无签名测试阶段）

为最大限度降低测试阶段的杀软启发式误报，`CairnHelper.exe` 已按 Windows 规范完成以下加固：

- **内置完整 PE 版本元数据**：已写入正规 `VS_VERSION_INFO`（`CompanyName`、`FileDescription`、`ProductName`、`FileVersion`、`OriginalFilename` 等）与多尺寸应用图标（`16/32/48/256`）。
- **标准 `asInvoker` 清单**：已嵌入 `RT_MANIFEST` 声明 `<requestedExecutionLevel level="asInvoker" uiAccess="false"/>` 与 Windows 10/11 兼容性，日常静默驻留零 UAC 弹窗。
- **纯净零加壳编译**：采用 Go 官方标准工具链直出，**严禁 UPX 等加壳/混淆器**，所有源码均在 `app\` 目录明文可查。

但在正式商业代码签名（EV / Trusted Signing）上线前的**无签名测试阶段**，从浏览器下载的新二进制仍可能触发系统或杀软的未知发布者提示：

1. **Windows SmartScreen 蓝色提示（「Windows 已保护你的电脑」）**：
   - 点击提示框左侧的 **「更多信息」** → 点击下方出现的 **「仍要运行」** 即可正常启动。
2. **Windows Defender / 360 安全卫士 / 腾讯电脑管家等拦截或隔离**：
   - 建议将 `CairnHelper.exe` 所在固定目录（例如 `D:\CairnHelper\`）加入杀软的 **信任区 / 排除项**；
   - Windows Defender 路径：`Windows 安全中心 → 病毒和威胁防护 → 管理设置 → 添加或删除排除项 → 添加文件夹`；
   - 360 安全卫士 / 腾讯电脑管家：在弹窗中选择「信任此文件 / 允许运行」，或在「信任区 / 隔离恢复」中将目录加入白名单。
3. **企业策略禁止运行未签名 `.exe` 时**：
   - 可在 `app\` 目录直接用 Go 1.24 官方工具链本地透明编译 `CairnHelper.exe`（零外部依赖，所有源码明文可审）。

---

## 方式二（纯本地离线时区切换脚本）

若仅需**脱离成蹊路由器**单独切换 Windows 本机时区与区域格式（不连接路由器、不配置 MCP、不驻留托盘），可直接采用纯明文 `.bat` / `.ps1` 离线脚本调用 Windows 原生命令完成切换（需以管理员身份运行），无任何后台进程或第三方依赖：

```powershell
# 示例：切回国内办公环境（北京时间 + 中文区域 + GeoID 45）
tzutil /s "China Standard Time"
Set-Culture zh-CN
Set-WinHomeLocation -GeoId 45

# 示例：切换海外标准环境（以美中时间为例，仅同步时区、保留中文界面避免财务/税务软件乱码）
tzutil /s "Central Standard Time"
```

> 如需一键保存为本地 `.ps1` / `.bat` 快捷脚本，可直接将上述原生命令按需写入独立脚本文件并右键「以管理员身份运行」；同样严禁修改输入法或网络代理设置。

---

## 目录文件说明

| 路径 | 说明 |
| --- | --- |
| `dist\CairnHelper.exe` | **【方式一·首选】** 纯 Go 单文件 Windows 托盘程序（内置完整版本信息、多尺寸图标与 `asInvoker` 清单，零黑框、零加壳、零外部 DLL） |
| `app\` | `CairnHelper.exe` 纯 Go 源码、单元测试与离线资源生成工具（零外部模块依赖，离线秒编） |
| `app\tools\genrsrc\main.go` | 纯 Go 离线 Windows 资源生成器（生成 `rsrc_windows_amd64.syso`、`assets\cairn.ico` 与 `assets\CairnHelper.manifest`） |
| `app\rsrc_windows_amd64.syso` | 编译期自动链接的 Windows x64 资源对象文件（VersionInfo + Icon + Manifest） |
| `start-helper.cmd` | 快捷启动脚本（直接拉起 `dist\CairnHelper.exe`） |
| `README.md` | 本使用说明 |

---

## 从源码重新编译（开发者）

无需任何外部工具或联网拉包，纯 Go 标准库即可离线重新生成 `.syso` 资源文件并编译：

```powershell
cd app
$env:CGO_ENABLED = '0'
$env:GOOS = 'windows'
$env:GOARCH = 'amd64'

# 1. 重新生成 Windows 资源文件（多尺寸图标 + VS_VERSION_INFO + asInvoker Manifest）
go run ./tools/genrsrc -out rsrc_windows_amd64.syso -ico assets/cairn.ico -manifest assets/CairnHelper.manifest

# 2. 运行全部单元测试
go test -v ./...

# 3. 干净编译（严禁使用 UPX 加壳，避免过度剥离以降低杀软启发式误报）
go build -trimpath -ldflags="-H=windowsgui" -o ..\dist\CairnHelper.exe .

# 4. 校验 PE 版本元数据已写入
(Get-Item ..\dist\CairnHelper.exe).VersionInfo | Format-List FileDescription, ProductName, CompanyName, FileVersion, OriginalFilename
```

---

## 安全与隐私承诺

- **零驱动、零黑框、零冲突**：不安装任何虚拟网卡或内核驱动，不修改 Windows 路由表；内置控制面板仅监听 `127.0.0.1`。
- **备份先行、无损合并**：写入任意 AI 客户端配置文件前强制生成 `.bak.<时间戳>` 备份；原 JSON 异常时立即中止写入。
- **白名单受控协同**：Tool Bus 哨兵仅开放 6 个明确白名单工具，路由器侧无法执行任意本机命令。
