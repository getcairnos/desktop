# CairnOS Desktop Companion（成蹊电脑助手）

[English](#english) | [中文](#中文)

---

<a id="中文"></a>
## 中文

**成蹊电脑助手（CairnHelper）** 是 **成蹊 CairnOS** 路由器的官方开源 Windows 桌面配套客户端（纯 Go 1.24 编写，零内核驱动、零黑框），用于局域网路由器管理、AI 客户端 MCP 协同与网络环境诊断：

- **自动发现与一键配对**：自动探测局域网内的成蹊 CairnOS 路由器并完成安全配对，零繁琐手工配置。
- **MCP 与 AI 工具一键配置同步**：自动识别本机已安装的桌面 AI 应用与编程助手，先备份原配置再无损同步路由器 MCP 端点。
- **网络体检与环境一致度同步**：一键检查本机系统代理、Hosts、DNS 与网卡状态，协助定位局域网及常见连通性问题。
- **异地组网漫游协同**：配合 CairnOS 路由器实现离家/出差时的内网安全漫游与远程桌面体检。
- **轻量托盘与本机控制面板**：常驻 Windows 系统托盘，内置仅监听 `127.0.0.1` 的本地 Web 控制面板，支持一键开机自启与完整卸载。

### 快速使用（Windows 64 位，当前版本 `v1.12.1`）

1. 前往 [Releases](https://github.com/getcairnos/desktop/releases) 页面下载最新版本：
   - **单文件安装器（推荐，无需管理员权限）**：`CairnHelper-Setup-v*-windows-amd64.exe`（或压缩包 `CairnHelper-Setup-v*-windows-amd64.zip`）；
   - **绿色免安装包**：`CairnHelper-v*-windows-amd64.zip`，解压后双击 `CairnHelper.exe` 运行。
2. 详细功能说明与常见问题请查看压缩包内附带的 `使用说明.html`。
3. **卸载方式**：通过 Windows「设置 → 应用 → 已安装的应用」卸载 `CairnHelper`，或关闭托盘程序后删除安装目录（`%LOCALAPPDATA%\CairnHelper`）与用户配置目录（`%LOCALAPPDATA%\Cairn`）即可彻底清理，不留任何系统驱动或残留服务。

### 从源码编译

需要 Go 1.24+（Windows x86_64）：

```powershell
cd app
go vet ./...
go test -count=1 ./...
go run ./tools/genrsrc -out rsrc_windows_amd64.syso -ico assets/cairn.ico -manifest assets/CairnHelper.manifest
$env:CGO_ENABLED="0"; $env:GOOS="windows"; $env:GOARCH="amd64"
go build -trimpath -ldflags "-H=windowsgui" -o ..\dist\CairnHelper.exe .
```

### 系统要求

- Windows 10 / Windows 11（64 位 x86_64）
- 建议与局域网内的成蹊 CairnOS 路由器配合使用

### 代码签名策略（Code Signing Policy）

Free code signing provided by [SignPath.io](https://signpath.io), certificate by [SignPath Foundation](https://signpath.org).

- 详细签名范围（`CairnHelper.exe` 与 `CairnHelper-Setup-*.exe`）、GitHub Actions 托管构建溯源、团队审批角色与安全隐私承诺请参阅 [CODE_SIGNING_POLICY.md](./CODE_SIGNING_POLICY.md)。
- 隐私承诺：除非用户或安装/操作者明确请求，本程序不会向任何其他网络系统传输任何信息。
- 安全漏洞披露请遵循 [SECURITY.md](./SECURITY.md)。

### 开源协议

本项目基于 [MIT License](./LICENSE) 开源。

---

<a id="english"></a>
## English

**CairnOS Desktop Companion (`CairnHelper`)** is the official open-source Windows desktop companion for **CairnOS** routers, written in pure Go (1.24+) with zero kernel drivers and a clean local web dashboard for LAN router management and network diagnostics.

### Key Features

- **Auto-Discovery & One-Click Pairing**: Automatically discovers CairnOS routers on the local network and completes secure token pairing.
- **MCP & AI Client Configuration Sync**: Detects installed desktop AI applications and IDEs, backs up existing configuration files safely, and syncs the router's local MCP endpoint.
- **Network Diagnostics & Environment Check**: Inspects Windows system proxy, hosts overrides, DNS settings, and network adapters to help diagnose connectivity issues.
- **Remote LAN Roaming Companion**: Works alongside CairnOS routers for secure remote LAN access and one-click RDP connectivity checks.
- **Lightweight Tray & Local-Only Web UI**: Runs quietly in the Windows system tray with a local web panel bound strictly to `127.0.0.1`, supporting optional autostart and clean uninstallation.

### Quick Start (Windows x86_64 — Current Release `v1.12.1`)

1. Download the latest release from [GitHub Releases](https://github.com/getcairnos/desktop/releases):
   - **Single-File Installer (recommended, zero-UAC)**: `CairnHelper-Setup-v*-windows-amd64.exe` (or archived as `CairnHelper-Setup-v*-windows-amd64.zip`).
   - **Portable Archive**: `CairnHelper-v*-windows-amd64.zip` — extract to any folder and run `CairnHelper.exe`.
2. Open `使用说明.html` inside the archive for detailed usage instructions.
3. **Uninstallation**: Uninstall `CairnHelper` via Windows **Settings → Apps → Installed apps**, or exit the tray app and delete `%LOCALAPPDATA%\CairnHelper` (and `%LOCALAPPDATA%\Cairn` to remove cached settings). No kernel drivers or system services are left behind.

### Build from Source

Requires Go 1.24+ on Windows x86_64:

```powershell
cd app
go vet ./...
go test -count=1 ./...
go run ./tools/genrsrc -out rsrc_windows_amd64.syso -ico assets/cairn.ico -manifest assets/CairnHelper.manifest
$env:CGO_ENABLED="0"; $env:GOOS="windows"; $env:GOARCH="amd64"
go build -trimpath -ldflags "-H=windowsgui" -o ..\dist\CairnHelper.exe .
```

### System Requirements

- Windows 10 / Windows 11 (64-bit x86_64)
- Designed to pair with a CairnOS router on your local network

### Code Signing Policy

Free code signing provided by [SignPath.io](https://signpath.io), certificate by [SignPath Foundation](https://signpath.org).

- All official signed Windows release artifacts (`CairnHelper.exe` and `CairnHelper-Setup-*.exe`) are built automatically from public source code on GitHub-hosted runners. See [CODE_SIGNING_POLICY.md](./CODE_SIGNING_POLICY.md) for full signing scope, build provenance, team roles, and security commitments.
- **Privacy**: This program will not transfer any information to other networked systems unless specifically requested by the user or the person installing or operating it.
- To report a security vulnerability, please follow [SECURITY.md](./SECURITY.md).

### License

This project is open source and licensed under the [MIT License](./LICENSE).
