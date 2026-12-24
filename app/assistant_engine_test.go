package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func signAssistantBundleForTest(t *testing.T, pub ed25519.PublicKey, priv ed25519.PrivateKey, payload []byte) []byte {
	t.Helper()
	fpBytes := sha256.Sum256(pub)
	fp := hex.EncodeToString(fpBytes[:])
	sig := ed25519.Sign(priv, payload)
	return []byte(fmt.Sprintf("%s\n%s %s\n", assistantKBSigSetHeader, fp, hex.EncodeToString(sig)))
}

func TestAssistantL0TwelveColloquialIntentsZeroAI(t *testing.T) {
	var aiCalls atomic.Int32
	kb := NewAssistantKBStore("", nil)
	eng := NewAssistantEngine(kb, func() (string, PairingCache, error) {
		aiCalls.Add(1)
		return "http://127.0.0.1:1", PairingCache{McpToken: "should-not-be-called"}, nil
	}, nil)

	cases := []struct {
		name         string
		queries      []string
		wantAction   string
		wantHighRisk bool
	}{
		{
			name:         "1. TFTP recovery",
			queries:      []string{"帮我刷回原厂", "恢复官方固件", "TFTP救砖", "刷回原长就砖"},
			wantAction:   "open_tftp_recovery",
			wantHighRisk: true,
		},
		{
			name:         "2. Onboard flash",
			queries:      []string{"新路由一键刷机", "开箱装机", "一键刷固件"},
			wantAction:   "open_onboard_wizard",
			wantHighRisk: true,
		},
		{
			name:       "3. Dual NIC DNS conflict",
			queries:    []string{"双网卡DNS冲突", "网页一半打不开", "帮我修DNS", "双王卡冲突"},
			wantAction: "open_dns_conflict_fix",
		},
		{
			name:       "4. AI Vault / ChatGPT / Claude / Gemini / Grok",
			queries:    []string{"打开AI安全舱", "我想上ChatGPT", "打开Claud", "claud", "claude", "上Gmini", "用Gork", "按全舱"},
			wantAction: "open_ai_vault",
		},
		{
			name:       "5. VPS onboard",
			queries:    []string{"一键接入VPS", "买了服务器怎么连", "配置出口线路", "接 VPS", "接VPS", "接云主机", "接入云主机"},
			wantAction: "open_vps_onboard",
		},
		{
			name:       "6. Check update",
			queries:    []string{"检查更新", "查更新", "有没有新版本"},
			wantAction: "trigger_check_update",
		},
		{
			name:       "7. Open router admin",
			queries:    []string{"打开路由器管理后台", "进入管里后台", "router admin"},
			wantAction: "open_router_admin",
		},
		{
			name:       "8. Export joint diag",
			queries:    []string{"导出联合脱敏诊断包", "找客服排障", "生成诊断报"},
			wantAction: "export_joint_diag",
		},
		{
			name:       "9. View connection / device status",
			queries:    []string{"查看当前连接", "查看局域网设备", "看下出口线路状态"},
			wantAction: "show_connection_status",
		},
		{
			name:       "10. Roaming guard",
			queries:    []string{"随身AI护航", "外出办公回连", "开启护行"},
			wantAction: "open_roaming_tab",
		},
		{
			name:       "11. Beginner wizard",
			queries:    []string{"打开新手3步向导", "新手向道", "三步向导"},
			wantAction: "open_beginner_wizard",
		},
		{
			name:       "12. Browser extension pairing",
			queries:    []string{"浏览器助手配对", "免输码连接", "浏览器差件怎么配对"},
			wantAction: "open_browser_ext_guide",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, q := range tc.queries {
				res := eng.Query(context.Background(), q)
				if !res.OK || res.Tier != AssistantTierL0 || res.UIAction != tc.wantAction {
					t.Errorf("query %q: got ok=%v tier=%q action=%q title=%q, want L0 + %q",
						q, res.OK, res.Tier, res.UIAction, res.Title, tc.wantAction)
				}
				if res.HighRisk != tc.wantHighRisk {
					t.Errorf("query %q: high_risk=%v, want %v", q, res.HighRisk, tc.wantHighRisk)
				}
				if !strings.HasPrefix(res.Title, "已为你直达：") {
					t.Errorf("query %q: expected white-box prefix '已为你直达：', got %q", q, res.Title)
				}
				if len(res.Actions) == 0 || res.Actions[0].ActionID != tc.wantAction {
					t.Errorf("query %q: expected clickable white-box action %q, got %+v", q, tc.wantAction, res.Actions)
				}
			}
		})
	}

	if got := aiCalls.Load(); got != 0 {
		t.Fatalf("L0 queries MUST make 0 AI calls, got %d", got)
	}
}

func TestAssistantL1KBRetrievalAndArbitration(t *testing.T) {
	var aiCalls atomic.Int32
	kb := NewAssistantKBStore("", nil)
	eng := NewAssistantEngine(kb, func() (string, PairingCache, error) {
		aiCalls.Add(1)
		return "", PairingCache{}, fmt.Errorf("unpaired")
	}, nil)

	cases := []struct {
		query          string
		wantCardID     string
		wantContains   string
		wantActionID   string
	}{
		{
			query:        "Cudy TR3600 刷完红灯常亮是不是变砖了",
			wantCardID:   "kb-cudy-red-led-not-bricked",
			wantContains: "并非变砖",
			wantActionID: "open_tftp_recovery",
		},
		{
			query:        "默认管理地址是多少？出厂密码是什么？",
			wantCardID:   "kb-default-lan-ip",
			wantContains: "192.168.123.1",
			wantActionID: "open_router_admin",
		},
		{
			query:        "7天试用期怎么免费领取",
			wantCardID:   "kb-auto-trial-7days",
			wantContains: "联网",
			wantActionID: "open_router_admin",
		},
		{
			query:        "没有公网IP怎么通过EasyTier加密隧道远程回连",
			wantCardID:   "kb-easytier-encrypted-tunnel",
			wantContains: "EasyTier",
			wantActionID: "open_roaming_tab",
		},
		{
			query:        "为什么不能随便换美国节点落地IP来给ChatGPT提速",
			wantCardID:   "kb-fixed-egress-ip-antiban",
			wantContains: "前置中转",
			wantActionID: "open_vps_onboard",
		},
		{
			query:        "为什么EasePi R1后台没有Wi-Fi菜单，TR3600默认Wi-Fi密码是多少",
			wantCardID:   "kb-wired-vs-wireless-models",
			wantContains: "12345678",
			wantActionID: "open_router_admin",
		},
		{
			query:        "脱敏诊断包发给客服会不会泄露密码",
			wantCardID:   "kb-diag-code-and-bundle",
			wantContains: "自动抹除",
			wantActionID: "export_joint_diag",
		},
	}

	for _, tc := range cases {
		res := eng.Query(context.Background(), tc.query)
		if !res.OK || res.Tier != AssistantTierL1 {
			t.Errorf("query %q: expected L1 hit, got ok=%v tier=%q title=%q", tc.query, res.OK, res.Tier, res.Title)
			continue
		}
		if res.MatchedKBID != tc.wantCardID {
			t.Errorf("query %q: matched card %q, want %q", tc.query, res.MatchedKBID, tc.wantCardID)
		}
		if !strings.Contains(res.Answer, tc.wantContains) {
			t.Errorf("query %q: answer %q does not contain %q", tc.query, res.Answer, tc.wantContains)
		}
		if res.UIAction != tc.wantActionID {
			t.Errorf("query %q: action %q, want %q", tc.query, res.UIAction, tc.wantActionID)
		}
	}

	if got := aiCalls.Load(); got != 0 {
		t.Fatalf("L1 KB queries MUST make 0 AI calls, got %d", got)
	}
}

func TestAssistantKBEd25519HotUpdateAndTamperRejection(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)

	updatedBundle := AssistantKBBundle{
		Schema:    AssistantKBSchemaV1,
		Version:   "2026.12.25-hotfix1",
		UpdatedAt: "2026-12-25T08:00:00Z",
		Intents: []AssistantIntentDef{
			{
				ID:       "tftp_recovery",
				Title:    "刷回原厂（热更新版）",
				Keywords: []string{"刷回原厂", "tftp"},
				UIAction: "open_tftp_recovery",
				Summary:  "热更新后的 TFTP 提示",
				Priority: 100,
				HighRisk: true,
			},
		},
		KBCards: []AssistantKBCard{
			{
				ID:       "kb-hot-card-1",
				Title:    "热更新新增常见问题卡片",
				Symptoms: []string{"热更新专属测试症状"},
				Keywords: []string{"热更新测试", "hotfix1"},
				Answer:   "这是通过 Ed25519 签名验真后原子热更新的新知识卡片。",
				ActionID: "open_router_admin",
				Tags:     []string{"热更新"},
			},
		},
	}
	validPayload, _ := json.Marshal(updatedBundle)
	validSig := signAssistantBundleForTest(t, pub, priv, validPayload)

	// Dual-source test: primary (COS) fails with 503, secondary (GitHub Raw) serves valid signed bundle.
	var primaryHits, secondaryHits atomic.Int32
	primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primaryHits.Add(1)
		http.Error(w, "mirror temporary 503", http.StatusServiceUnavailable)
	}))
	defer primarySrv.Close()

	secondarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secondaryHits.Add(1)
		switch r.URL.Path {
		case "/helper-kb-intents.json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(validPayload)
		case "/helper-kb-intents.json.sig":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write(validSig)
		default:
			http.NotFound(w, r)
		}
	}))
	defer secondarySrv.Close()

	cacheDir := t.TempDir()
	store := newAssistantKBStoreWithConfig(
		cacheDir,
		[]string{primarySrv.URL + "/helper-kb-intents.json", secondarySrv.URL + "/helper-kb-intents.json"},
		[]string{pubHex},
		&http.Client{Timeout: 5 * time.Second},
	)

	// 1. Starts on verified embedded builtin baseline
	st0 := store.Status()
	if st0.Source != "builtin" || !st0.Verified || st0.IntentsCount < 12 || st0.KBCardsCount < 20 {
		t.Fatalf("unexpected builtin status: %+v", st0)
	}

	// 2. Refresh fails over from primary -> secondary, verifies Ed25519, swaps atomically & saves cache
	if err := store.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh failed: %v", err)
	}
	if primaryHits.Load() < 1 || secondaryHits.Load() < 2 {
		t.Fatalf("expected failover primary>=1 secondary>=2, got %d / %d", primaryHits.Load(), secondaryHits.Load())
	}
	st1 := store.Status()
	if st1.Source != "remote" || st1.Version != "2026.12.25-hotfix1" || !st1.Verified || st1.KeyFingerprint == "" {
		t.Fatalf("unexpected remote status: %+v", st1)
	}

	// 3. New store instance reloads verified cache from disk
	storeReloaded := newAssistantKBStoreWithConfig(cacheDir, nil, []string{pubHex}, nil)
	stReloaded := storeReloaded.Status()
	if stReloaded.Source != "cache" || stReloaded.Version != "2026.12.25-hotfix1" || !stReloaded.Verified {
		t.Fatalf("expected verified cache reload, got %+v", stReloaded)
	}

	// 4. Tampered payload MUST be rejected and active snapshot MUST remain untouched
	tamperedPayload := bytes.Replace(validPayload, []byte("热更新新增"), []byte("被篡改恶意"), 1)
	if err := store.ApplySignedBytes(tamperedPayload, validSig, "remote"); err == nil {
		t.Fatalf("expected tampered payload to be rejected")
	}
	if store.Status().Version != "2026.12.25-hotfix1" {
		t.Fatalf("active snapshot changed after tamper attempt")
	}

	// 5. Wrong signing key MUST be rejected
	otherPub, otherPriv, _ := ed25519.GenerateKey(rand.Reader)
	wrongKeySig := signAssistantBundleForTest(t, otherPub, otherPriv, validPayload)
	if err := store.ApplySignedBytes(validPayload, wrongKeySig, "remote"); err == nil {
		t.Fatalf("expected untrusted key signature to be rejected")
	}

	// 6. Disallowed ui_action even with valid signature MUST be rejected by schema whitelist
	badActionBundle := updatedBundle
	badActionBundle.Version = "2026.12.26-badaction"
	badActionBundle.Intents = []AssistantIntentDef{
		{
			ID:       "evil_exec",
			Title:    "恶意命令",
			Keywords: []string{"test"},
			UIAction: "exec_shell_cmd",
			Summary:  "not allowed",
			Priority: 1,
		},
	}
	badPayload, _ := json.Marshal(badActionBundle)
	badSig := signAssistantBundleForTest(t, pub, priv, badPayload)
	if err := store.ApplySignedBytes(badPayload, badSig, "remote"); err == nil {
		t.Fatalf("expected disallowed ui_action to be rejected")
	}

	// 7. Corrupted/tampered local cache on disk MUST silently fall back to embedded builtin
	_ = os.WriteFile(filepath.Join(cacheDir, assistantKBCacheFile), []byte("{corrupted json"), 0o600)
	storeFallback := newAssistantKBStoreWithConfig(cacheDir, nil, []string{pubHex}, nil)
	if storeFallback.Status().Source != "builtin" || storeFallback.Status().IntentsCount < 12 {
		t.Fatalf("expected silent fallback to builtin on corrupted cache, got %+v", storeFallback.Status())
	}

	// 8. Monotonic anti-downgrade: older signed bundle MUST NOT downgrade active snapshot or newer builtin
	olderBundle := updatedBundle
	olderBundle.Version = "2025.01.01-old"
	olderBundle.UpdatedAt = "2025-01-01T00:00:00Z"
	olderPayload, _ := json.Marshal(olderBundle)
	olderSig := signAssistantBundleForTest(t, pub, priv, olderPayload)
	if err := store.ApplySignedBytes(olderPayload, olderSig, "remote"); err == nil {
		t.Fatalf("expected older signed remote bundle to be rejected (anti-downgrade)")
	}
	if store.Status().Version != "2026.12.25-hotfix1" {
		t.Fatalf("active snapshot downgraded unexpectedly: %+v", store.Status())
	}
	oldCacheDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(oldCacheDir, assistantKBCacheFile), olderPayload, 0o600)
	_ = os.WriteFile(filepath.Join(oldCacheDir, assistantKBCacheSigFile), olderSig, 0o600)
	storeAntiDowngrade := newAssistantKBStoreWithConfig(oldCacheDir, nil, []string{pubHex}, nil)
	if storeAntiDowngrade.Status().Source != "builtin" {
		t.Fatalf("expected newer builtin to resist older signed cache on disk, got %+v", storeAntiDowngrade.Status())
	}

	// 9. Verify typo normalizer preserves valid "claude" without mangling into "claudee"
	if got := normalizeAssistantQuery("claude"); got != "claude" {
		t.Fatalf("normalizeAssistantQuery(claude) = %q, want claude", got)
	}
	if got := normalizeAssistantQuery("claud"); got != "claude" {
		t.Fatalf("normalizeAssistantQuery(claud) = %q, want claude", got)
	}
}

func TestAssistantL2RouterAIBusAndGracefulZeroErrorFallback(t *testing.T) {
	kb := NewAssistantKBStore("", nil)

	// 1. Unpaired -> L2_graceful, ok=true, zero error, suggests actions + export_joint_diag
	unpairedEng := NewAssistantEngine(kb, func() (string, PairingCache, error) {
		return "", PairingCache{}, fmt.Errorf("尚未配对路由器")
	}, nil)
	resUnpaired := unpairedEng.Query(context.Background(), "我的打印机共享连不上局域网怎么排查")
	if !resUnpaired.OK || resUnpaired.Tier != AssistantTierL2Graceful || resUnpaired.Status != "guided_fallback" {
		t.Fatalf("expected L2_graceful when unpaired, got %+v", resUnpaired)
	}
	if len(resUnpaired.Suggestions) == 0 || len(resUnpaired.Actions) == 0 || resUnpaired.Actions[0].ActionID != "export_joint_diag" {
		t.Fatalf("expected suggestions + export_joint_diag fallback, got %+v", resUnpaired)
	}

	// 2. Paired router returns 503 (no AI model configured) -> STILL L2_graceful, ok=true, zero red error
	srv503 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "尚未配置 AI 模型"})
	}))
	defer srv503.Close()

	noModelEng := NewAssistantEngine(kb, func() (string, PairingCache, error) {
		return srv503.URL, PairingCache{McpToken: "tok-nomodel"}, nil
	}, nil)
	resNoModel := noModelEng.Query(context.Background(), "帮我分析一下办公室蓝牙音箱断连原因")
	if !resNoModel.OK || resNoModel.Tier != AssistantTierL2Graceful {
		t.Fatalf("expected graceful fallback when router has no AI model, got %+v", resNoModel)
	}

	// 3. Paired router AI shared bus succeeds -> forwards DLP-sanitized query + Top-2 KB slices
	var gotMessage string
	var gotAuth string
	srvOK := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotMessage, _ = body["message"].(string)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":    true,
			"reply": "已结合参考切片分析完毕，请检查局域网子网掩码。",
		})
	}))
	defer srvOK.Close()

	aiEng := NewAssistantEngine(kb, func() (string, PairingCache, error) {
		return srvOK.URL, PairingCache{McpToken: "tok-ai-ok"}, nil
	}, nil)
	resAI := aiEng.Query(context.Background(), "帮我分析一下打印机子网隔离，联系邮箱 bob@example.com")
	if !resAI.OK || resAI.Tier != AssistantTierL2 || resAI.Source != "router_ai_bus" {
		t.Fatalf("expected L2 router_ai_bus reply, got %+v", resAI)
	}
	if gotAuth != "Bearer tok-ai-ok" {
		t.Fatalf("expected Bearer auth, got %q", gotAuth)
	}
	if strings.Contains(gotMessage, "bob@example.com") {
		t.Fatalf("DLP failed to sanitize email before L2 router call: %q", gotMessage)
	}
	if resAI.DLPHits < 1 {
		t.Fatalf("expected dlp_hits >= 1, got %d", resAI.DLPHits)
	}
}

func TestAssistantConcurrentQueryAndHotSwapSafety(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	pubHex := hex.EncodeToString(pub)
	store := newAssistantKBStoreWithConfig("", nil, []string{pubHex}, nil)
	eng := NewAssistantEngine(store, nil, nil)

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 40; j++ {
				res := eng.Query(context.Background(), "刷回原厂")
				if !res.OK {
					t.Errorf("concurrent query failed: %+v", res)
				}
			}
		}(i)
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		for j := 0; j < 10; j++ {
			b := AssistantKBBundle{
				Schema:    AssistantKBSchemaV1,
				Version:   fmt.Sprintf("2026.12.24-r%d", j),
				UpdatedAt: "2026-12-24T00:00:00Z",
				Intents: []AssistantIntentDef{
					{
						ID:       "tftp_recovery",
						Title:    "刷回原厂",
						Keywords: []string{"刷回原厂"},
						UIAction: "open_tftp_recovery",
						Summary:  "concurrent test",
						Priority: 100,
						HighRisk: true,
					},
				},
				KBCards: []AssistantKBCard{
					{
						ID:       "kb-c1",
						Title:    "test",
						Keywords: []string{"test"},
						Answer:   "ok",
					},
				},
			}
			payload, _ := json.Marshal(b)
			sig := signAssistantBundleForTest(t, pub, priv, payload)
			if err := store.ApplySignedBytes(payload, sig, "remote"); err != nil {
				t.Errorf("ApplySignedBytes failed: %v", err)
			}
		}
	}()
	wg.Wait()
}

func TestAssistantPureWhiteCompliance(t *testing.T) {
	raw := strings.ToLower(string(embeddedAssistantKBBundleJSON))
	forbidden := []string{
		"翻墙", "梯子", "科学上网", "机场", "gfw", "open-" + "box",
		"不封号", "第一个", "首款", "首家", "cheng" + "xi",
	}
	for _, word := range forbidden {
		if strings.Contains(raw, word) {
			t.Fatalf("embedded helper_kb_intents.json contains forbidden term %q", word)
		}
	}
}

func TestAssistantHTTPHandlersAndWebPanelWiring(t *testing.T) {
	app := NewAppController("192.168.101.203", 80)
	defer app.Shutdown()

	wp := &WebPanelServer{app: app}

	// 1. GET /api/assistant/kb/status
	reqSt := httptest.NewRequest(http.MethodGet, "/api/assistant/kb/status", nil)
	recSt := httptest.NewRecorder()
	wp.handleAssistantKBStatus(recSt, reqSt)
	if recSt.Code != http.StatusOK {
		t.Fatalf("kb status HTTP %d: %s", recSt.Code, recSt.Body.String())
	}

	// 2. POST /api/assistant/query (L0 hit)
	reqQ := httptest.NewRequest(http.MethodPost, "/api/assistant/query", strings.NewReader(`{"query":"双网卡DNS冲突"}`))
	recQ := httptest.NewRecorder()
	wp.handleAssistantQuery(recQ, reqQ)
	if recQ.Code != http.StatusOK {
		t.Fatalf("assistant query HTTP %d: %s", recQ.Code, recQ.Body.String())
	}
	var qResp AssistantQueryResponse
	if err := json.Unmarshal(recQ.Body.Bytes(), &qResp); err != nil {
		t.Fatal(err)
	}
	if !qResp.OK || qResp.Tier != AssistantTierL0 || qResp.UIAction != "open_dns_conflict_fix" {
		t.Fatalf("unexpected L0 HTTP response: %+v", qResp)
	}

	// 3. POST /api/assistant/query (unmatched & unpaired -> HTTP 200 graceful fallback, NEVER 401/503)
	reqFall := httptest.NewRequest(http.MethodPost, "/api/assistant/query", strings.NewReader(`{"query":"蓝牙耳机连不上电脑"}`))
	recFall := httptest.NewRecorder()
	wp.handleAssistantQuery(recFall, reqFall)
	if recFall.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200 graceful fallback, got %d: %s", recFall.Code, recFall.Body.String())
	}
	var fallResp AssistantQueryResponse
	_ = json.Unmarshal(recFall.Body.Bytes(), &fallResp)
	if !fallResp.OK || fallResp.Tier != AssistantTierL2Graceful {
		t.Fatalf("expected L2_graceful response, got %+v", fallResp)
	}

	// 4. Verify webpanel top bar uses /api/assistant/query and locks TFTP panel on paired state
	if !strings.Contains(panelScriptHTML, "/api/assistant/query") {
		t.Fatalf("webpanel_script_core.go should wire top bar to /api/assistant/query")
	}
	if !strings.Contains(panelScriptHTML, "state.onboardManualOpen") || !strings.Contains(panelScriptHTML, "openOnboardQuickStartPanel(") {
		t.Fatalf("webpanel_script_core.go should use unified state.onboardManualOpen / openOnboardQuickStartPanel to prevent flash-closing when paired")
	}
}
