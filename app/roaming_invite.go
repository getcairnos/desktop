package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

const (
	RoamingInviteScheme            = "cairn-roam://"
	DefaultRoamingInviteWaitWindow = 45 * time.Second
	DefaultRoamingInviteDirectWait = 2 * time.Second
	MissingEasyTierBundleMessage   = "本机缺少零驱动漫游引擎（easytier-core.exe / Packet.dll），请解压【CairnHelper-Windows-完整绿色包.zip】运行"
	TunnelClaimInvalidCodeMessage  = "异地隧道已连通，但该配对码已失效或已被使用。无需重连隧道，直接输入管理员新给的 8 位配对码即可完成配对。"
)

var defaultRoamingClaimRetryDelays = []time.Duration{
	1500 * time.Millisecond,
	3000 * time.Millisecond,
}

// RoamingInviteEasyTier matches the router-side compact JSON schema for EasyTier zero-driver roaming.
type RoamingInviteEasyTier struct {
	NetworkName   string   `json:"n"`
	NetworkSecret string   `json:"s,omitempty"`
	Peers         []string `json:"p,omitempty"`
	EnableKCP     bool     `json:"k,omitempty"`
}

// RoamingInvitePayload matches the router-side 1-line remote roaming invite payload (cairn-roam://<base64url-JSON>).
type RoamingInvitePayload struct {
	Version      int                    `json:"v"`
	RouterName   string                 `json:"rn,omitempty"`
	HomeLanIP    string                 `json:"ip,omitempty"`
	HomePort     int                    `json:"pt,omitempty"`
	PairCode     string                 `json:"pc"` // 8-character unified pairing code, normalized to ABCD-EFGH
	RouterMeshIP string                 `json:"mip"`
	EasyTier     *RoamingInviteEasyTier `json:"et"`
}

// RoamingInviteResult is the structured white-box response returned by ApplyRoamingInviteCode.
type RoamingInviteResult struct {
	OK                  bool   `json:"ok"`
	ConnectedVia        string `json:"connected_via"`  // "lan" | "easytier_no_tun"
	RouterName          string `json:"router_name"`
	ProxyBaseURL        string `json:"proxy_base_url"` // e.g. "http://127.0.0.1:18080/v1"
	TunnelReadyUnpaired bool   `json:"tunnel_ready_unpaired,omitempty"`
	Message             string `json:"message"`
}

// ParseRoamingInviteCode parses and validates a 1-line "cairn-roam://<base64url-JSON>" remote invite code.
// It supports base64.RawURLEncoding (no padding) as well as padded base64.URLEncoding.
func ParseRoamingInviteCode(raw string) (*RoamingInvitePayload, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, fmt.Errorf("远程接入码不能为空，请粘贴路由器生成的 cairn-roam:// 接入码")
	}
	if len(trimmed) < len(RoamingInviteScheme) || !strings.EqualFold(trimmed[:len(RoamingInviteScheme)], RoamingInviteScheme) {
		return nil, fmt.Errorf("远程接入码格式错误：必须以 %s 开头", RoamingInviteScheme)
	}

	encoded := trimmed[len(RoamingInviteScheme):]
	// Strip accidental line breaks, full-width spaces, or zero-width chars introduced when copying from chat apps.
	encoded = strings.Map(func(r rune) rune {
		switch r {
		case ' ', '\t', '\r', '\n', '\u3000', '\u00a0', '\u200b', '\u200c', '\u200d', '\ufeff', '\u2060', '\u00ad', '\u200e', '\u200f':
			return -1
		}
		return r
	}, encoded)
	if encoded == "" {
		return nil, fmt.Errorf("远程接入码内容为空，请重新复制完整的 cairn-roam:// 接入码")
	}

	// Accept both RawURLEncoding (no '=') and standard URLEncoding (with '=' padding).
	decoded, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(encoded, "="))
	if err != nil {
		return nil, fmt.Errorf("远程接入码 Base64 解码失败，请确认已完整复制接入码（未截断或夹杂多余字符）")
	}

	var payload RoamingInvitePayload
	if err := json.Unmarshal(decoded, &payload); err != nil {
		return nil, fmt.Errorf("远程接入码 JSON 内容无效，请重新从公司路由器生成接入码")
	}

	payload.RouterName = strings.TrimSpace(payload.RouterName)
	payload.HomeLanIP = strings.TrimSpace(payload.HomeLanIP)
	payload.PairCode = strings.TrimSpace(payload.PairCode)
	payload.RouterMeshIP = strings.TrimSpace(payload.RouterMeshIP)
	if payload.EasyTier != nil {
		payload.EasyTier.NetworkName = strings.TrimSpace(payload.EasyTier.NetworkName)
		payload.EasyTier.NetworkSecret = strings.TrimSpace(payload.EasyTier.NetworkSecret)
		cleanPeers := make([]string, 0, len(payload.EasyTier.Peers))
		for _, p := range payload.EasyTier.Peers {
			if cp := strings.TrimSpace(p); cp != "" {
				cleanPeers = append(cleanPeers, cp)
			}
		}
		payload.EasyTier.Peers = cleanPeers
	}

	if payload.Version < 1 {
		return nil, fmt.Errorf("远程接入码版本号无效（v=%d），请升级路由器或重新生成接入码", payload.Version)
	}
	if payload.PairCode == "" {
		return nil, fmt.Errorf("远程接入码缺少配对码（pc），请重新从公司路由器生成接入码")
	}
	normalizedPC, pcErr := NormalizePairCode(payload.PairCode)
	if pcErr != nil {
		return nil, fmt.Errorf("远程接入码中的配对码（pc）不是 8 位 ABCD-EFGH 格式，请在升级后的公司路由器上重新生成接入码")
	}
	payload.PairCode = normalizedPC
	if payload.RouterMeshIP == "" {
		return nil, fmt.Errorf("远程接入码缺少路由器组网地址（mip），请确认路由器已开启 EasyTier 异地组网")
	}
	if payload.EasyTier == nil || payload.EasyTier.NetworkName == "" {
		return nil, fmt.Errorf("远程接入码缺少 EasyTier 组网配置（et.n），请确认路由器已开启 EasyTier 异地组网")
	}

	return &payload, nil
}

// BuildRoamingHomeProfileFromInvite builds a persisted RoamingHomeProfile from a parsed invite payload.
func BuildRoamingHomeProfileFromInvite(payload *RoamingInvitePayload) RoamingHomeProfile {
	homeIP := strings.TrimSpace(payload.HomeLanIP)
	if homeIP == "" {
		homeIP = DefaultRouterIP
	}
	homePort := payload.HomePort
	if homePort <= 0 || homePort > 65535 {
		homePort = DefaultRouterPort
	}
	routerName := strings.TrimSpace(payload.RouterName)
	if routerName == "" {
		routerName = "成蹊 CairnOS"
	}

	var peers []string
	if payload.EasyTier != nil && len(payload.EasyTier.Peers) > 0 {
		peers = make([]string, len(payload.EasyTier.Peers))
		copy(peers, payload.EasyTier.Peers)
	}

	return RoamingHomeProfile{
		RouterName:     routerName,
		HomeLANIP:      homeIP,
		HomeRouterPort: homePort,
		MeshEnabled:    true,
		MeshTunnelIP:   payload.RouterMeshIP,
		MeshProvider:   "native-easytier",
		EasyTierRoaming: &EasyTierRoamingConfig{
			Enabled:       true,
			NetworkName:   payload.EasyTier.NetworkName,
			NetworkSecret: payload.EasyTier.NetworkSecret,
			Peers:         peers,
			EnableKCP:     payload.EasyTier.EnableKCP,
			RouterMeshIP:  payload.RouterMeshIP,
		},
		SyncedAt: time.Now().Format("2006-01-02 15:04:05"),
	}
}

// ApplyRoamingInviteCode executes the full 1-line remote roaming invite onboarding loop:
//  1. Parse & validate cairn-roam://... invite code;
//  2. Persist RoamingHomeProfile (0600) to roaming_profile.json;
//  3. Enable RoamingAutoTunnelEnabled=true and persist helper_settings.json;
//  4. Fast-probe office LAN (2s); if unreachable, validate easytier-core.exe + Packet.dll
//     and launch zero-driver EasyTier --no-tun tunnel (up to 45s);
//  5. Claim the 8-character unified pairing code (ABCD-EFGH) via POST /api/pairing/claim
//     (client_type "host") over the connected endpoint to obtain McpToken,
//     persist pairing.json (keeping company HomeLanIP while routing roaming traffic via 127.0.0.1:<port>);
//  6. Return structured RoamingInviteResult.
func (a *AppController) ApplyRoamingInviteCode(ctx context.Context, rawCode string) (*RoamingInviteResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	payload, err := ParseRoamingInviteCode(rawCode)
	if err != nil {
		return nil, err
	}

	prof := BuildRoamingHomeProfileFromInvite(payload)

	// Step 2: Persist RoamingHomeProfile with 0600 permissions.
	if a.roaming != nil {
		if err := a.roaming.SetHomeProfile(prof); err != nil {
			return nil, fmt.Errorf("保存远程漫游档案失败：%w", err)
		}
	} else {
		if err := SaveRoamingProfileAt(GetRoamingProfileCachePath(), prof); err != nil {
			return nil, fmt.Errorf("保存远程漫游档案失败：%w", err)
		}
	}

	// Step 3: Enable RoamingAutoTunnelEnabled=true and persist helper_settings.json.
	a.mu.Lock()
	a.roamingAutoTunnel = true
	a.routerIP = prof.HomeLANIP
	a.routerPort = prof.HomeRouterPort
	a.pairing = true
	a.pairMessage = "正在应用 1 行远程接入码并建立公司路由器连接..."
	cid := a.clientID
	cname := a.clientName
	sPath := a.settingsPath
	settings := a.currentSettingsLocked()
	directOvr := a.roamingInviteDirectClientOvr
	waitTimeout := a.roamingInviteWaitTimeout
	retryDelays := a.roamingClaimRetryDelays
	a.mu.Unlock()
	if retryDelays == nil {
		retryDelays = defaultRoamingClaimRetryDelays
	}

	if waitTimeout <= 0 {
		waitTimeout = DefaultRoamingInviteWaitWindow
	}
	if strings.TrimSpace(sPath) != "" {
		if err := SaveHelperSettingsAt(sPath, settings); err != nil {
			a.setPairingError(fmt.Sprintf("保存漫游配置失败：%v", err))
			return nil, fmt.Errorf("保存漫游配置失败：%w", err)
		}
	}
	if a.roamingTunnel != nil {
		_ = a.roamingTunnel.Start()
		autoOn := true
		_ = a.roamingTunnel.ApplyConfig(&autoOn, nil)
	}

	// Step 4: Fast 2s probe on office HomeLanIP:HomePort; fallback to zero-driver EasyTier --no-tun tunnel.
	lanRC := directOvr
	if lanRC == nil {
		lanRC = NewRouterClient(prof.HomeLANIP, prof.HomeRouterPort)
	}
	probeCtx, probeCancel := context.WithTimeout(ctx, DefaultRoamingInviteDirectWait)
	lanProbe := lanRC.ProbeSession(probeCtx)
	probeCancel()

	var (
		connectedVia string
		claimRC      *RouterClient
		proxyEntry   string
	)
	if lanProbe.Reachable {
		connectedVia = "lan"
		claimRC = lanRC
		if a.roamingTunnel != nil {
			a.roamingTunnel.OnRoamingStateChanged(RoamingStatus{
				State:          RoamingStateAtHomeLAN,
				ActiveEndpoint: prof.HomeLANIP,
				LatencyMs:      lanProbe.LatencyMs,
			}, &prof)
			proxyEntry = fmt.Sprintf("http://127.0.0.1:%d", a.roamingTunnel.LocalProxyPort())
		} else {
			proxyEntry = fmt.Sprintf("http://127.0.0.1:%d", NormalizeRoamingLocalProxyPort(a.roamingProxyPort))
		}
	} else {
		if a.roamingTunnel == nil {
			a.setPairingError("零驱动漫游隧道模块未初始化")
			return nil, fmt.Errorf("零驱动漫游隧道模块未初始化")
		}
		if a.roamingTunnel.findBinary() == "" {
			a.setPairingError(MissingEasyTierBundleMessage)
			return nil, fmt.Errorf("%s", MissingEasyTierBundleMessage)
		}

		a.mu.Lock()
		a.pairMessage = "公司局域网直连不可达，正在拉起 EasyTier 零驱动隧道回连公司路由器..."
		a.mu.Unlock()

		entryURL, tunErr := a.roamingTunnel.ConnectWithProfile(ctx, prof, waitTimeout)
		if tunErr != nil {
			a.setPairingError(tunErr.Error())
			return nil, tunErr
		}
		connectedVia = "easytier_no_tun"
		proxyEntry = entryURL
		claimRC = NewRouterClient(prof.HomeLANIP, prof.HomeRouterPort)
		claimRC.BaseURL = entryURL
	}

	// Step 5: Claim the 8-character unified pairing code via /api/pairing/claim over the connected router endpoint.
	// When the tunnel has just come up, transient first-packet timeouts / connection resets / 5xx are retried
	// briefly while keeping the tunnel intact; explicit business rejections (400/401/403/404/410) stop immediately.
	a.mu.Lock()
	if connectedVia == "easytier_no_tun" {
		a.pairMessage = "异地隧道已通，正在自动完成最后一步配对..."
	} else {
		a.pairMessage = "已连通公司路由器，正在自动认领配对凭证..."
	}
	a.mu.Unlock()

	var (
		creds   PairingCache
		lastErr error
	)
	totalRetries := len(retryDelays)
	for attempt := 0; attempt <= totalRetries; attempt++ {
		if attempt > 0 {
			a.mu.Lock()
			if connectedVia == "easytier_no_tun" {
				a.pairMessage = fmt.Sprintf("隧道已通，正在自动完成最后一步配对（重试 %d/%d）...", attempt, totalRetries)
			} else {
				a.pairMessage = fmt.Sprintf("正在自动完成最后一步配对（重试 %d/%d）...", attempt, totalRetries)
			}
			a.mu.Unlock()

			delay := retryDelays[attempt-1]
			if delay > 0 {
				timer := time.NewTimer(delay)
				select {
				case <-ctx.Done():
					timer.Stop()
					lastErr = ctx.Err()
					attempt = totalRetries // break out
					continue
				case <-timer.C:
				}
			}
		}

		creds, lastErr = claimRC.ClaimPairCode(ctx, payload.PairCode, cid, cname)
		if lastErr == nil {
			break
		}
		retryable, _ := classifyRoamingClaimError(ctx, lastErr)
		if !retryable {
			break
		}
	}

	if lastErr != nil {
		if connectedVia == "easytier_no_tun" {
			_, isBizInvalid := classifyRoamingClaimError(ctx, lastErr)
			proxyBaseURL := strings.TrimRight(proxyEntry, "/") + "/v1"
			var userMsg string
			switch {
			case isBizInvalid:
				userMsg = TunnelClaimInvalidCodeMessage
			case IsHTTPStatus(lastErr, http.StatusTooManyRequests):
				userMsg = "异地隧道已连通，但配对尝试过于频繁，请 1 分钟后直接输入 8 位配对码完成配对（无需重连隧道）。"
			default:
				userMsg = fmt.Sprintf("异地隧道已连通，但自动配对暂时失败（%v）。隧道已保持连接，无需重连，可直接输入 8 位配对码完成最后一步。", lastErr)
			}
			a.setPairingError(userMsg)
			return &RoamingInviteResult{
				OK:                  false,
				ConnectedVia:        connectedVia,
				RouterName:          prof.RouterName,
				ProxyBaseURL:        proxyBaseURL,
				TunnelReadyUnpaired: true,
				Message:             userMsg,
			}, errors.New(userMsg)
		}
		a.setPairingError(lastErr.Error())
		return nil, lastErr
	}

	// Always preserve company HomeLanIP / HomePort while ensuring ongoing roaming communication
	// can seamlessly traverse the local unified entry 127.0.0.1:<localProxyPort>.
	creds.RouterIP = prof.HomeLANIP
	creds.RouterPort = prof.HomeRouterPort
	if connectedVia == "easytier_no_tun" && strings.TrimSpace(proxyEntry) != "" {
		cleanEntry := strings.TrimRight(strings.TrimSpace(proxyEntry), "/")
		creds.McpURL = cleanEntry + DefaultMcpPath
		creds.BusURL = cleanEntry + "/api/ai-butler/bus"
	}

	a.finishPairing(creds)

	proxyBaseURL := strings.TrimRight(proxyEntry, "/") + "/v1"
	viaDesc := "公司局域网直连"
	if connectedVia == "easytier_no_tun" {
		viaDesc = "EasyTier 零驱动隧道（免虚拟网卡）"
	}
	msg := fmt.Sprintf("已通过%s成功接入「%s」，自动领取凭证并同步本机 AI 工具。统一本机入口：%s", viaDesc, prof.RouterName, proxyBaseURL)

	a.mu.Lock()
	a.pairMessage = msg
	a.mu.Unlock()

	return &RoamingInviteResult{
		OK:           true,
		ConnectedVia: connectedVia,
		RouterName:   prof.RouterName,
		ProxyBaseURL: proxyBaseURL,
		Message:      msg,
	}, nil
}

func classifyRoamingClaimError(ctx context.Context, err error) (retryable bool, businessInvalid bool) {
	if err == nil {
		return false, false
	}
	if ctx != nil && ctx.Err() != nil {
		return false, false
	}
	if errors.Is(err, context.Canceled) {
		return false, false
	}
	var he *HTTPStatusError
	if errors.As(err, &he) {
		switch {
		case he.StatusCode >= 500 || he.StatusCode == http.StatusRequestTimeout:
			return true, false
		case he.StatusCode == http.StatusBadRequest ||
			he.StatusCode == http.StatusUnauthorized ||
			he.StatusCode == http.StatusForbidden ||
			he.StatusCode == http.StatusNotFound ||
			he.StatusCode == http.StatusGone:
			return false, true
		default:
			// Other 4xx such as 429 Too Many Requests should not be retried immediately.
			return false, false
		}
	}
	// Non-HTTP errors (EOF, connection reset, transient dial/read timeout while parent ctx is alive) are retryable.
	return true, false
}

func (a *AppController) setPairingError(msg string) {
	a.mu.Lock()
	a.pairing = false
	a.pairMessage = msg
	a.mu.Unlock()
}
