---
name: cairn-onboard
description: >-
  成蹊 CairnOS 10 分钟新手极速开箱向导。优先调用 cairn-desktop 本地 MCP 的 11 个开箱与排障工具（含 0 弹窗全自动刷写 Cudy 原厂过渡包 onboard_flash_cudy_stock 与纯 Go SSH 安装），
  支持共享 6 阶段进度接力、副驾实时弹窗提醒、断网期交由电脑助手离线一键急救、阶段 6 本机 AI 环境一键体检与一键脱敏诊断摘要。
---

# 成蹊 CairnOS 极速开箱向导

读完后**先调用 `onboard_progress()` 获取实时 6 阶段开箱进度（接力棒）**，无需用户复述已完成步骤，直接从当前未完成阶段推进。每步话术简短直白（≤ 5 行），凡需等待超过 15 秒先告知预计耗时与正常现象。

## 铁律与双端分工
1. **联网阶段用 11 个 `cairn-desktop` 工具**：`onboard_progress`、`onboard_net_inspect`、`onboard_router_fingerprint`、`onboard_firmware_fetch`、`onboard_flash_cudy_stock`、`onboard_flash_watch`、`onboard_finalize_mcp`、`onboard_post_setup_check`、`onboard_env_audit`、`onboard_diag_summary`、`onboard_notify_user`。
2. **三条绝对红线（零翻车、零烧积分、零锁定）**：
   - **严禁自行 `curl` 盲猜 Cudy 原厂登录接口或暴力尝试默认密码**（Cudy 原厂 10 次错误即触发防爆破锁定！统一使用 `onboard_flash_cudy_stock`，它内置单次即停防锁定与硬件/SHA-256 双重硬校验）。
   - **严禁拉起付费 `workbuddy-computer-use` 电脑操控去点系统文件选择框或路由器原厂网页**（既烧积分又易被系统弹窗卡死）。
   - **严禁在配对超时或任何阶段自行 SSH 进路由器 `grep` 前端 JS、翻找源码或手工改配置**：若 `onboard_finalize_mcp` 网页授权超时，直接调 `onboard_notify_user` 提醒用户在路由器管理台点「允许」或改用 8 位配对码重试，绝不私自 SSH 排查。
3. **副驾实时提醒**：凡需要用户介入操作（设置路由器管理密码、点击允许确认框、在电脑助手填原厂密码，或降级手动上传过渡包）前，先调用 `onboard_notify_user(stage, title, message)` 把清晰指引实时推到AI 电脑助手面板顶部高亮条。
4. **断网不断档分工**：拔插网线/刷机/U-Boot 断网期间，WorkBuddy 无法联网对话时，**提前告知用户直接点「AI 电脑助手」面板里的「断网期离线急救」按钮**（一键探测网线与路由器 / 备份并设静态 IP / 一键恢复自动获取 DHCP），无需手工敲命令；通网后点电脑助手高亮的「网络已通 · 复制开场白继续」回来，第一时间调 `onboard_progress` 无缝续接。
5. **防误触光猫 + 高速精简**：直连判定只看 `onboard_net_inspect` 返回的本机网卡自身 IPv4，严禁猜网口颜色（一律看机身背面丝印）；已就绪步骤直接跳过，不做多余探测，仅在物理插拔/提供已改原厂密码/设密码/点授权/登录/确认清理时暂停。

---

## 6 阶段共享开箱进度

### Stage 1/6：关联 WorkBuddy 与预先下载固件
1. 若 `onboard_progress` 显示 Stage 1 已完成，直接确认机型（默认 `cudy_tr3600_v1`；支持 `cudy_tr3000_256mb_v1`、`linkease_easepi_r1`）并调用 `onboard_firmware_fetch(device_model, reveal_in_explorer=false)` 趁有网先把固件下好并校验 SHA-256（过渡包 `.bin` 落盘至 `下载\CairnOS-Firmware\`，后台自动安装的 `.tar.gz` 存于内部缓存目录避免二选一混淆）。
2. 拿到可直接兜底 `Ctrl+V` 粘贴的 `copy_paste_path`；若返回 `coming_soon`，告知正式包筹备中并附 `fallback_url` 停止刷机。

### Stage 2/6：刷机与首次通网（0 弹窗全自动刷机 + 纯 Go SSH 自动装入）
1. 先调用 `onboard_net_inspect(refresh_dhcp=false)`；若 `disconnect_risk == true`，先按 `disconnect_warning` 提醒用户**连手机热点或 Wi-Fi**，或者告知用户：**断网也没关系，直接用「AI 电脑助手 → 断网期离线急救」完成探测与通网**。
2. 接线一律按机身背面丝印（TR3600：`2.5G WAN`/`LAN`；TR3000 & EasePi R1：`WAN`/`LAN`）。
3. **原厂 `cudy_stock`（`192.168.10.1`）首选 0 弹窗全自动刷写流程**：
   - 先确认已通过 `onboard_firmware_fetch` 下好并校验过渡包；
   - **首选直接调用 `onboard_flash_cudy_stock(gateway_ip="192.168.10.1", device_model="cudy_tr3600_v1")` 全自动完成过渡包刷写（0 浏览器、0 弹窗、0 积分）**；
   - **仅当返回 `auth_required`（用户改过原厂密码）时**：注意 8 位数字密码在对话中易被隐私脱敏器替换，优先调 `onboard_notify_user` 引导用户在「AI 电脑助手」的「原厂密码安全输入」填入密码点「暂存供 AI 刷机」（零落盘、绕过脱敏），或直接点「直接刷过渡包」；暂存完成后再不带密码重试 `onboard_flash_cudy_stock` **1 次**（绝不盲猜）；
   - **仅当返回不兼容/上传被拒需降级时**：调 `onboard_notify_user` 引导用户 5 秒手传（打开 `http://192.168.10.1` → `设置 → 固件升级 → 本地升级` → `Ctrl+V` 粘贴 `copy_paste_path` 点升级）。
4. `onboard_flash_cudy_stock` 返回 `flashing_started: true` 后，AI 立即全自动接管：告知用户路由器正在刷写过渡包并重启（约 60~90 秒，请勿断电），轮询 `onboard_flash_watch(gateway_ip="192.168.1.1", refresh_dhcp=true)` 至 `openwrt_ready`。
5. `cudy_two_step_tarball` 调 `onboard_flash_watch(gateway_ip="192.168.1.1", action="install_tarball", tarball_path=<onboard_firmware_fetch 返回的 cairnos 内部缓存路径>, expected_board_match="cudy,tr3600")` 通过内置纯 Go SSH 自动装入成蹊 CairnOS；其他机型在后台上传成蹊固件（取消勾选 Keep settings）。
6. 成蹊 CairnOS 上线后默认网段为 **`192.168.123.1`**（兼容旧版 `192.168.103.1`），先用 `onboard_flash_watch(action="poll", refresh_dhcp=true)` 确认上线，调 `onboard_notify_user` 提醒用户打开管理台设置 **8~64 位** 管理员密码并插好宽带 `WAN` 口，随后调 `onboard_finalize_mcp(gateway_ip=<当前网关，如 192.168.123.1>)` 完成静默配对并写入正式 `cairn` MCP，再用 `onboard_post_setup_check()` 免重启验活。
7. **正式 `cairn` MCP 信任引导**：配对成功后，提醒用户在 WorkBuddy 左下角「+」→ 连接器 → 右上角白色「自定义连接器」找到 `cairn` 点信任，再点击AI 电脑助手的「重启 WorkBuddy」并新开对话。

### Stage 3/6：路由器与出口就绪
1. 核对路由器已配对且固定出口在线（启用完整 `cairn` 工具后可配置固定出口与前置中转）。
2. 无线机型告知默认 Wi-Fi 为 `OpenWrt` / `OpenWrt-5G`（密码 `12345678`）；EasePi R1 纯有线跳过无线提示。

### Stage 4/6 & Stage 5/6：创建 AI 安全舱与账号准备
1. 若 `onboard_progress` 显示尚未创建 AI 安全舱，引导用户在电脑助手 **「护航 → AI 安全舱」** 一键创建独立隔离浏览器舱。
2. 引导用户启动 AI 安全舱并登录自己的 AI 账号（若电脑同时连着 Wi-Fi 与有线双网卡，提醒确保默认出网网关指向新路由器，防止时区与 IP 错位）。

### Stage 6/6：本机 AI 客户端环境一键体检与正式 MCP 接力
1. 调用只读工具 `onboard_env_audit()`，检查本机冲突代理环境变量（`HTTP_PROXY` / `HTTPS_PROXY` / `ALL_PROXY`，单独存在的 `NO_PROXY` 不误报）、冲突 Windows 系统代理、第三方虚拟网卡及固定出口就绪态。
2. 若发现可清理项，列出发现项与原因，引导用户在电脑助手「本机 AI 环境一键体检」点击确认清理（自动备份、绝不碰系统关键变量或强杀进程）；全部干净后播报 `🎉 [6/6] 开箱与本机 AI 环境体检全部完成！`。
3. 如用户遇到连接/时区/安全舱/扩展异常，随时调用只读工具 `onboard_diag_summary()` 获取 ≤ 12 行脱敏诊断摘要（零公网 IP、零凭据）秒级定位原因。
4. **正式 MCP 接力（提供给用户直接复制）**：在 WorkBuddy「自定义连接器」信任 `cairn` 并重启后发送「`请用正式 cairn MCP 检查路由器状态，帮我一键装齐 ai-service / native-remote-lan 核心插件，或按 guide.md 接入我的自有服务器（全程走 MCP，免手点路由器网页）。`」。
