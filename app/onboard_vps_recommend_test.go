package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestSanitizeHTTPSURL(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"https://www.aliyun.com/", "https://www.aliyun.com/"},
		{"http://www.aliyun.com/", ""},
		{"javascript:alert(1)", ""},
		{"data:text/html,<script>alert(1)</script>", ""},
		{"vbscript:msgbox(1)", ""},
		{"https://user:pass@www.aliyun.com/", ""},
		{"https://www.aliyun.com/\nInjected", ""},
		{"https://", ""},
		{"", ""},
	}
	for _, tc := range cases {
		got := sanitizeHTTPSURL(tc.in)
		if got != tc.want {
			t.Errorf("sanitizeHTTPSURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestClassifyBroadbandISP(t *testing.T) {
	cases := []struct {
		country string
		ispText string
		want    string
	}{
		{"中国", "电信", "china_telecom"},
		{"CN", "AS4134 CHINANET-BACKBONE", "china_telecom"},
		{"中国", "联通", "china_unicom"},
		{"CN", "AS4837 China Unicom", "china_unicom"},
		{"中国", "移动", "china_mobile"},
		{"CN", "AS9808 China Mobile Communications", "china_mobile"},
		{"US", "AS15169 Google LLC", "overseas"},
		{"中国", "", "unknown"},
	}
	for _, tc := range cases {
		got := classifyBroadbandISP(tc.country, tc.ispText)
		if got != tc.want {
			t.Errorf("classifyBroadbandISP(%q, %q) = %q, want %q", tc.country, tc.ispText, got, tc.want)
		}
	}
}

func TestFallbackCatalogLicensedMainstreamOnly(t *testing.T) {
	fb := defaultFallbackVPSPickCatalog()
	if len(fb.Providers) != 5 {
		t.Fatalf("expected 5 licensed mainstream cloud providers, got %d", len(fb.Providers))
	}
	for _, p := range fb.Providers {
		if p.Category != "domestic" && p.Category != "global" {
			t.Fatalf("unexpected category %q for %s", p.Category, p.ID)
		}
		if !strings.HasPrefix(p.OfficialURL, "https://") || strings.Contains(p.OfficialURL, "?") {
			t.Fatalf("official_url must be clean https homepage without query params, got %q", p.OfficialURL)
		}
	}
}

func TestVPSRecommend_CloudFetchCacheAndFallback(t *testing.T) {
	origURL := vpsPicksCloudURLOverride
	origClient := vpsRecommendHTTPClient
	origHook := vpsISPDetectHook
	defer func() {
		vpsPicksCloudURLOverride = origURL
		vpsRecommendHTTPClient = origClient
		vpsISPDetectHook = origHook
		resetVPSPicksCacheForTest()
	}()

	resetVPSPicksCacheForTest()

	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"schema_version": "cairnos.vps.picks.v3",
			"updated_at": "2026-12-23",
			"providers": [
				{
					"id": "bad-xss",
					"name": "Evil XSS",
					"category": "global",
					"match_domains": ["evil.example"],
					"official_url": "javascript:alert(1)"
				},
				{
					"id": "aliyun-ecs",
					"name": "阿里云（ECS / 轻量应用服务器）",
					"short_name": "阿里云",
					"category": "domestic",
					"match_domains": ["aliyun.com"],
					"match_keywords": ["aliyun", "阿里云"],
					"region": "香港或海外节点",
					"recommended_isp": ["china_telecom", "china_unicom", "china_mobile"],
					"line_type": "标准云主机",
					"recommended_os": "Debian 12 (64-bit)",
					"recommended_spec": "KVM · 1C1G+",
					"official_url": "https://www.aliyun.com/minisite/goods?userCode=jw5z3udv",
					"is_ad": true,
					"ad_label": "广告",
					"promo_desc": "阿里云官方云大使通道 · 新客户首购享 8 折官方补贴",
					"verified": true
				},
				{
					"id": "aws-ec2",
					"name": "AWS（Lightsail / EC2）",
					"short_name": "AWS",
					"category": "global",
					"match_domains": ["aws.amazon.com"],
					"match_keywords": ["aws", "amazon"],
					"region": "全球多地域",
					"recommended_isp": ["china_telecom", "china_unicom", "china_mobile", "overseas"],
					"line_type": "国际主流持牌公有云",
					"recommended_os": "Debian 12 (64-bit)",
					"recommended_spec": "KVM · 1C1G+",
					"official_url": "https://aws.amazon.com/",
					"verified": true
				}
			]
		}`))
	}))
	defer srv.Close()

	vpsPicksCloudURLOverride = srv.URL
	vpsRecommendHTTPClient = srv.Client()
	vpsISPDetectHook = func(ctx context.Context) ispDetectResult {
		return ispDetectResult{ISP: "china_unicom", Region: "中国 · 上海"}
	}

	// 1) Empty query: returns quick_nav (domestic + global) and ISP advice, 0 unsolicited provider cards
	respEmpty := buildVPSRecommendResponse(context.Background(), "direct", "auto", "")
	if !respEmpty.OK || respEmpty.Source != "cloud" {
		t.Fatalf("expected cloud source, got %+v", respEmpty)
	}
	if len(respEmpty.Providers) != 0 {
		t.Fatalf("expected 0 provider cards when query is empty, got %+v", respEmpty.Providers)
	}
	if len(respEmpty.QuickNav) != 2 {
		t.Fatalf("expected 2 valid quick_nav items (XSS filtered out), got %+v", respEmpty.QuickNav)
	}

	// 2) Query AWS URL -> cache hit + official_url
	respAWS := buildVPSRecommendResponse(context.Background(), "direct", "china_unicom", "https://console.aws.amazon.com/ec2")
	if respAWS.Source != "cache" || atomic.LoadInt32(&hits) != 1 {
		t.Fatalf("expected cache hit (hits=1), got source=%q hits=%d", respAWS.Source, atomic.LoadInt32(&hits))
	}
	if len(respAWS.Providers) != 1 || respAWS.Providers[0].ID != "aws-ec2" || respAWS.Providers[0].OfficialURL != "https://aws.amazon.com/" {
		t.Fatalf("expected aws-ec2 match, got %+v", respAWS.Providers)
	}

	// 3) Query domestic cloud (aliyun.com) -> verifies is_ad / ad_label / promo_desc passthrough
	respAli := buildVPSRecommendResponse(context.Background(), "hk_transit", "china_telecom", "aliyun.com")
	if len(respAli.Providers) != 1 || respAli.Providers[0].ID != "aliyun-ecs" || respAli.Providers[0].MatchBadge != "中转适配" || !respAli.Providers[0].IsAd || respAli.Providers[0].AdLabel != "广告" {
		t.Fatalf("expected aliyun-ecs match with ad_label, got %+v", respAli.Providers)
	}

	// 4) Unknown cloud domain -> generic Linux adaptation card
	respUnknown := buildVPSRecommendResponse(context.Background(), "direct", "china_telecom", "https://mycloud.example.org/order")
	if len(respUnknown.Providers) != 1 || !respUnknown.Providers[0].Generic || respUnknown.Providers[0].OfficialURL != "" {
		t.Fatalf("expected generic Linux adaptation card for unknown domain, got %+v", respUnknown.Providers)
	}

	// 5) Offline fallback when cloud fails
	resetVPSPicksCacheForTest()
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer failSrv.Close()
	vpsPicksCloudURLOverride = failSrv.URL
	vpsRecommendHTTPClient = failSrv.Client()

	respFallback := buildVPSRecommendResponse(context.Background(), "direct", "china_telecom", "cloud.google.com")
	if !respFallback.OK || respFallback.Source != "fallback" || len(respFallback.Providers) != 1 || respFallback.Providers[0].ID != "google-cloud" {
		t.Fatalf("expected fallback google-cloud match, got %+v", respFallback)
	}
}

func TestHandleOnboardVPSRecommend_HTTPGuardsAndStaticHTML(t *testing.T) {
	origURL := vpsPicksCloudURLOverride
	origClient := vpsRecommendHTTPClient
	origHook := vpsISPDetectHook
	defer func() {
		vpsPicksCloudURLOverride = origURL
		vpsRecommendHTTPClient = origClient
		vpsISPDetectHook = origHook
		resetVPSPicksCacheForTest()
	}()

	resetVPSPicksCacheForTest()
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer failSrv.Close()
	vpsPicksCloudURLOverride = failSrv.URL
	vpsRecommendHTTPClient = failSrv.Client()
	vpsISPDetectHook = func(ctx context.Context) ispDetectResult {
		return ispDetectResult{ISP: "china_telecom", Region: "中国 · 北京"}
	}

	wp := &WebPanelServer{port: 18618}

	// Method POST must be rejected (405)
	postReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/onboard/vps/recommend", nil)
	postReq.RemoteAddr = "127.0.0.1:50001"
	postRec := httptest.NewRecorder()
	wp.handleOnboardVPSRecommend(postRec, postReq)
	if postRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for POST, got %d", postRec.Code)
	}

	// Cross-origin GET must be rejected (403)
	badReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18618/api/onboard/vps/recommend", nil)
	badReq.RemoteAddr = "127.0.0.1:50002"
	badReq.Header.Set("Origin", "https://evil.example")
	badRec := httptest.NewRecorder()
	wp.handleOnboardVPSRecommend(badRec, badReq)
	if badRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin GET, got %d", badRec.Code)
	}

	// Same-origin GET succeeds
	okReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18618/api/onboard/vps/recommend?mode=direct&isp=auto", nil)
	okReq.RemoteAddr = "127.0.0.1:50003"
	okRec := httptest.NewRecorder()
	wp.handleOnboardVPSRecommend(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d %s", okRec.Code, okRec.Body.String())
	}
	var out VPSRecommendResponse
	if err := json.Unmarshal(okRec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode json: %v", err)
	}
	if !out.OK || out.DetectedISP != "china_telecom" || len(out.Providers) != 0 || len(out.QuickNav) != 5 {
		t.Fatalf("unexpected empty-query response: %+v", out)
	}

	if !strings.Contains(panelBodyHTML, "vpsProviderQueryInput") || !strings.Contains(panelBodyHTML, "vpsQuickNavBox") {
		t.Fatalf("expected passive query input and quick-nav container in HTML")
	}
}
