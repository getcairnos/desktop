# CairnOS Desktop Companion（成蹊电脑助手）

[English](#english) | [中文](#中文)

---

<a id="中文"></a>
## 中文

**成蹊电脑助手（CairnHelper）** 是成蹊（CairnOS）AI 路由器的官方 Windows 桌面配套客户端（单文件 Go 绿色免安装），负责将本机与局域网内的成蹊 AI 路由器高效协同：

- **自动发现与一键配对**：自动探测局域网内的成蹊 AI 路由器并完成安全配对，零繁琐手工配置。
- **MCP 与 AI 工具一键配置同步**：自动识别本机已安装的 AI 客户端与编程助手，安全备份原配置并一键同步路由器 MCP 工具总线。
- **网络体检与环境一致度同步**：一键检查本机系统代理、Hosts、DNS 与虚拟网卡状态，实时监测应用级网络状态，协助定位连通性问题。
- **异地组网漫游协同**：配合路由器实现离家/出差时的内网安全漫游与原 IP 透明直连（含远程桌面一键体检）。
- **本机算力协同与托盘常驻**：轻量级系统托盘驻留，支持本机算力桥接与本地 Web 控制面板可视化管理。

### 快速使用（Windows 64 位）

1. 前往 [Releases](https://github.com/getcairnos/desktop/releases) 页面，下载最新版本绿色压缩包 `CairnHelper-v*-windows-amd64.zip`。
2. 解压到本地任意目录，双击运行 `CairnHelper.exe`（程序将在系统托盘驻留并可打开本地控制面板）。
3. 详细功能说明与常见问题请打开压缩包内附带的 `使用说明.html`。

### 从源码编译

需要 Go 1.22+（Windows x86_64）：

```powershell
cd app
go vet ./...
go test -count=1 ./...
$env:CGO_ENABLED="0"; $env:GOOS="windows"; $env:GOARCH="amd64"
go build -trimpath -ldflags "-s -w -H=windowsgui" -o ..\dist\CairnHelper.exe .
```

### 系统要求

- Windows 10 / Windows 11（64 位 x86_64）
- 建议与局域网内的成蹊（CairnOS）AI 路由器配合使用

### 代码签名策略（Code Signing Policy）

Free code signing provided by [SignPath.io](https://signpath.io), certificate by [SignPath Foundation](https://signpath.org).

- 详细签名范围、GitHub Actions 托管构建溯源、团队审批角色与安全隐私承诺请参阅 [CODE_SIGNING_POLICY.md](./CODE_SIGNING_POLICY.md)。
- 安全漏洞披露请遵循 [SECURITY.md](./SECURITY.md)。

### 开源协议

本项目基于 [MIT License](./LICENSE) 开源。

---

<a id="english"></a>
## English

**CairnOS Desktop Companion (`CairnHelper`)** is the official portable Windows desktop companion for CairnOS AI Routers, written in pure Go with zero external runtime dependencies.

### Key Features

- **Auto-Discovery & One-Click Pairing**: Automatically discovers CairnOS routers on the LAN and completes secure token pairing.
- **MCP & AI Client Sync**: Detects installed desktop AI apps/IDEs, backs up existing configurations safely, and syncs the router's MCP endpoint.
- **Network Doctor & Environment Telemetry**: Inspects Windows system proxy, hosts overrides, DNS, and virtual tunnel adapters, plus real-time application telemetry.
- **Remote LAN Roaming**: Works with CairnOS routers for secure remote LAN access and transparent direct-IP roaming, including a one-click RDP diagnostic check.
- **Lightweight Tray & Local Web Panel**: Runs quietly in the Windows system tray with a clean local Web UI for status monitoring and configuration.

### Quick Start (Windows x86_64)

1. Download the latest portable archive `CairnHelper-v*-windows-amd64.zip` from [Releases](https://github.com/getcairnos/desktop/releases).
2. Extract to any folder and double-click `CairnHelper.exe`.
3. Open `使用说明.html` inside the archive for detailed usage instructions.

### Build from Source

Requires Go 1.22+ on Windows x86_64:

```powershell
cd app
go vet ./...
go test -count=1 ./...
$env:CGO_ENABLED="0"; $env:GOOS="windows"; $env:GOARCH="amd64"
go build -trimpath -ldflags "-s -w -H=windowsgui" -o ..\dist\CairnHelper.exe .
```

### System Requirements

- Windows 10 / Windows 11 (64-bit x86_64)
- Designed to pair with a CairnOS AI Router on your local network

### Code Signing Policy

Free code signing provided by [SignPath.io](https://signpath.io), certificate by [SignPath Foundation](https://signpath.org).

- All official Windows release binaries (`CairnHelper.exe`) are built automatically from public source code on GitHub-hosted runners. See [CODE_SIGNING_POLICY.md](./CODE_SIGNING_POLICY.md) for full signing scope, build provenance, team roles, and security commitments.
- To report a security vulnerability, please follow [SECURITY.md](./SECURITY.md).

### License

This project is open source and licensed under the [MIT License](./LICENSE).
