package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

type fakeComputeSSHRunner struct {
	mu       sync.Mutex
	commands []string
	onRun    func(cmd string) (string, string, error)
}

func (f *fakeComputeSSHRunner) Run(ctx context.Context, cmd string) (string, string, error) {
	f.mu.Lock()
	f.commands = append(f.commands, cmd)
	fn := f.onRun
	f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	if fn != nil {
		return fn(cmd)
	}
	return "", "", nil
}

func (f *fakeComputeSSHRunner) Close() error { return nil }

func TestComputeNodeVPSInputSanitizationAndInjectionGuards(t *testing.T) {
	t.Run("strips zero-width and trims password/fields while preserving internal password spaces", func(t *testing.T) {
		v, pw, err := validateComputeNodeVPSRequest(ComputeNodeVPSStartRequest{
			Host:     "\uFEFF 198.51.\u200B100.25 \t\r\n",
			Port:     2222,
			Username: "\u200B root \u2060",
			Password: "\uFEFF \tMy Pass\u200DWord!99\r\n ",
			NodeName: "\u200C US-Compute-01 \u200B",
		})
		if err != nil {
			t.Fatalf("unexpected validation error: %v", err)
		}
		defer zeroBytes(pw)
		if v.Host != "198.51.100.25" {
			t.Fatalf("expected host 198.51.100.25, got %q", v.Host)
		}
		if v.Port != 2222 {
			t.Fatalf("expected port 2222, got %d", v.Port)
		}
		if v.Username != "root" {
			t.Fatalf("expected username root, got %q", v.Username)
		}
		if string(pw) != "My PassWord!99" {
			t.Fatalf("expected cleaned password %q, got %q", "My PassWord!99", string(pw))
		}
		if v.NodeName != "US-Compute-01" {
			t.Fatalf("expected node name US-Compute-01, got %q", v.NodeName)
		}
	})

	t.Run("rejects empty-after-sanitization password and shell injection payloads", func(t *testing.T) {
		badCases := []ComputeNodeVPSStartRequest{
			{Host: "198.51.100.25", Password: " \t\r\n\u200B\uFEFF "},
			{Host: "198.51.100.25;rm -rf /", Password: "ok"},
			{Host: "198.51.100.25", Port: 70000, Password: "ok"},
			{Host: "198.51.100.25", Username: "root;id", Password: "ok"},
			{Host: "198.51.100.25", Password: "ok", NodeName: "node$(whoami)"},
			{Host: "198.51.100.25", Password: "ok", NodeName: "node`id`"},
			{Host: "198.51.100.25", Password: "ok", NodeName: "node;touch /tmp/pwn"},
			{Host: "198.51.100.25", Password: "ok", InstallCLIs: []string{"claude;id"}},
			{Host: "198.51.100.25", Password: "ok", InstallCLIs: []string{"bash"}},
			{Host: "198.51.100.25", Password: "ok", InstallCLIs: []string{"$(whoami)"}},
			{Host: "198.51.100.25", Password: "ok", InstallCLIs: []string{""}},
		}
		for i, tc := range badCases {
			if _, pw, err := validateComputeNodeVPSRequest(tc); err == nil {
				zeroBytes(pw)
				t.Fatalf("case %d expected validation error, got nil", i)
			}
		}
	})

	t.Run("validateComputeInstallCLIs strictly allowlists and deduplicates claude/codex/gemini", func(t *testing.T) {
		got, err := validateComputeInstallCLIs([]string{" Claude ", "codex", "CLAUDE", "gemini"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 3 || got[0] != "claude" || got[1] != "codex" || got[2] != "gemini" {
			t.Fatalf("expected [claude codex gemini], got %+v", got)
		}
		if _, err := buildComputeCLIInstallCommand("root", []string{"claude;rm -rf /"}); err == nil {
			t.Fatalf("expected injection in buildComputeCLIInstallCommand to fail")
		}
		cmd, err := buildComputeCLIInstallCommand("ubuntu", []string{"claude", "gemini"})
		if err != nil {
			t.Fatalf("unexpected error building CLI install command: %v", err)
		}
		for _, want := range []string{
			`https://deb.nodesource.com/setup_20.x`,
			`sudo -n npm install -g --no-audit --no-fund '@anthropic-ai/claude-code'`,
			`sudo -n npm install -g --no-audit --no-fund '@google/gemini-cli'`,
			`command -v 'claude'`,
			`command -v 'gemini'`,
			`sudo -n systemctl restart cairn-compute-agent`,
		} {
			if !strings.Contains(cmd, want) {
				t.Fatalf("expected CLI install command to contain %q, got:\n%s", want, cmd)
			}
		}
		rootCmd, err := buildComputeCLIInstallCommand("root", []string{"codex"})
		if err != nil {
			t.Fatalf("unexpected error building root CLI install command: %v", err)
		}
		if !strings.Contains(rootCmd, "&& systemctl restart cairn-compute-agent") || strings.Contains(rootCmd, "sudo -n systemctl restart cairn-compute-agent") {
			t.Fatalf("expected root CLI install command to restart cairn-compute-agent without sudo, got:\n%s", rootCmd)
		}
		if strings.Contains(cmd, "@openai/codex") {
			t.Fatalf("unselected codex package must not appear in CLI install command")
		}
	})

	t.Run("buildComputeAgentInstallCommand blocks malicious router params and quotes all args safely", func(t *testing.T) {
		if _, err := buildComputeAgentInstallCommand("root", "https://example.com/i.sh", "", "http://10.126.126.1;id", "ABCD-1234", "node1", false, "", "", nil, false); err == nil {
			t.Fatalf("expected router_url injection to be rejected")
		}
		if _, err := buildComputeAgentInstallCommand("root", "https://example.com/i.sh", "", "http://10.126.126.1", "ABCD-1234;id", "node1", false, "", "", nil, false); err == nil {
			t.Fatalf("expected pair_code injection to be rejected")
		}
		if _, err := buildComputeAgentInstallCommand("root", "http://evil.example.com/i.sh", "", "http://10.126.126.1", "ABCD-1234", "node1", false, "", "", nil, false); err == nil {
			t.Fatalf("expected non-HTTPS script URL to be rejected")
		}
		if _, err := buildComputeAgentInstallCommand("root", "https://example.com/i.sh", "", "http://10.126.126.1", "ABCD-1234", "node1", true, "net1", "sec1", []string{"tcp://1.2.3.4:11010;id"}, false); err == nil {
			t.Fatalf("expected malicious mesh_peer to be rejected")
		}

		cmd, err := buildComputeAgentInstallCommand(
			"ubuntu",
			"https://cairn-test-1251061640.cos.ap-guangzhou.myqcloud.com/apps/install-compute-agent.sh",
			"https://raw.githubusercontent.com/getcairnos/desktop/main/scripts/install-compute-agent.sh",
			"http://10.126.126.1",
			"ABCD-EFGH",
			"US-Compute-01",
			true,
			"cairn-mesh",
			"s3cr3t'quote",
			[]string{"tcp://198.51.100.1:11010"},
			false,
		)
		if err != nil {
			t.Fatalf("expected valid install command, got error: %v", err)
		}
		for _, want := range []string{
			`mktemp '/tmp/cairn-compute-install.XXXXXX.sh'`,
			`trap 'rm -f -- "$_s"' EXIT`,
			`sudo -n bash "$_s"`,
			`--router 'http://10.126.126.1'`,
			`--pair-code 'ABCD-EFGH'`,
			`--node-name 'US-Compute-01'`,
			`--mesh-name 'cairn-mesh'`,
			`--mesh-secret 's3cr3t'\''quote'`,
			`--mesh-peers 'tcp://198.51.100.1:11010'`,
		} {
			if !strings.Contains(cmd, want) {
				t.Fatalf("expected command to contain %q, got:\n%s", want, cmd)
			}
		}
		// Pure-white invariant: never installs third-party global npm/CLIs silently.
		for _, forbidden := range []string{"npm install", "@anthropic-ai", "@openai/codex", "gemini-cli"} {
			if strings.Contains(cmd, forbidden) {
				t.Fatalf("pure-white violation: command must not contain %q", forbidden)
			}
		}
	})
}

func TestComputeNodeVPSPipelineNoSecretLeakAndRAMThresholds(t *testing.T) {
	const (
		secretPassword   = "SuperSecretSSHPass#2026"
		secretRouterTok  = "tok_router_admin_secret_987654"
		secretPairCode   = "PAIR-9988-XYZZ"
		secretMeshSecret = "MeshSecretKey_778899"
	)

	runScenario := func(t *testing.T, memKB int, wantLowMemWarn bool) ComputeNodeVPSStatus {
		t.Helper()
		var onlineAfterInstall bool
		var mu sync.Mutex
		routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/ai-bus/compute-node/linux-onboarding":
				if r.Header.Get("Authorization") != "Bearer "+secretRouterTok {
					w.WriteHeader(http.StatusUnauthorized)
					_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "unauthorized"})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok":                          true,
					"pair_code":                   secretPairCode,
					"router_url":                  "http://10.126.126.1",
					"mesh_enabled":                true,
					"mesh_network_name":           "cairn-net",
					"mesh_network_secret":         secretMeshSecret,
					"mesh_peers":                  []string{"tcp://198.51.100.9:11010"},
					"install_script_url":          computeVPSDefaultInstallScriptURL,
					"install_script_fallback_url": computeVPSDefaultInstallScriptFallbackURL,
				})
			case "/api/ai-bus/status":
				mu.Lock()
				ready := onlineAfterInstall
				mu.Unlock()
				nodes := []map[string]any{}
				if ready {
					nodes = append(nodes, map[string]any{
						"node_id":     "node-linux-01",
						"device_name": "US-Compute-01",
						"os":          "linux",
						"online":      true,
					})
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "nodes": nodes})
			default:
				http.NotFound(w, r)
			}
		}))
		defer routerSrv.Close()

		runner := &fakeComputeSSHRunner{
			onRun: func(cmd string) (string, string, error) {
				if strings.Contains(cmd, "uname -s") {
					return "OS=Linux\nARCH=x86_64\nMEM_KB=" + strconvItoa(memKB) + "\nSWAP_KB=0\n", "", nil
				}
				mu.Lock()
				onlineAfterInstall = true
				mu.Unlock()
				// Deliberately echo secrets in stdout/stderr to verify redaction.
				return "[4/4] ok pair=" + secretPairCode + " secret=" + secretMeshSecret + " pw=" + secretPassword, "Authorization: Bearer " + secretRouterTok, nil
			},
		}

		eng := newComputeNodeVPSDeployEngineWithDeps(computeNodeVPSDeployDeps{
			getRouterConn: func() (vpsRouterConnInfo, error) {
				return vpsRouterConnInfo{
					BaseURL:  routerSrv.URL,
					Token:    secretRouterTok,
					RouterIP: "192.168.103.1",
				}, nil
			},
			dialSSH: func(ctx context.Context, host string, port int, username, authType string, password, privateKey []byte) (vpsSSHRunner, error) {
				if string(password) != secretPassword {
					return nil, errors.New("wrong password")
				}
				return runner, nil
			},
			statusPollStep: 10 * time.Millisecond,
			statusPollMax:  3,
		})

		_, already, err := eng.Start(ComputeNodeVPSStartRequest{
			Host:     "198.51.100.88",
			Port:     22,
			Username: "root",
			Password: "  " + secretPassword + "\r\n",
			NodeName: "US-Compute-01",
		})
		if err != nil || already {
			t.Fatalf("Start failed: already=%v err=%v", already, err)
		}

		deadline := time.Now().Add(3 * time.Second)
		var st ComputeNodeVPSStatus
		for time.Now().Before(deadline) {
			st = eng.Status()
			if st.State == computeVPSStateDone || st.State == computeVPSStateError {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if st.State != computeVPSStateDone {
			t.Fatalf("expected state done, got %+v", st)
		}
		if st.Result == nil || !st.Result.NodeOnline || st.Result.RegisteredNodeID != "node-linux-01" {
			t.Fatalf("expected online registered node, got %+v", st.Result)
		}
		if wantLowMemWarn && st.Result.LowMemWarning == "" {
			t.Fatalf("expected low memory warning for %d KB RAM", memKB)
		}
		if !wantLowMemWarn && st.Result.LowMemWarning != "" {
			t.Fatalf("did not expect low memory warning for 1G+ VPS (%d KB), got %q", memKB, st.Result.LowMemWarning)
		}

		rawJSON, _ := json.Marshal(st)
		blob := string(rawJSON)
		for _, sec := range []string{secretPassword, secretRouterTok, secretPairCode, secretMeshSecret} {
			if strings.Contains(blob, sec) {
				t.Fatalf("SECURITY VIOLATION: secret %q leaked in status JSON: %s", sec, blob)
			}
		}
		return st
	}

	t.Run("1C1G VPS (~980MB) passes green without low-mem warning", func(t *testing.T) {
		st := runScenario(t, 980*1024, false)
		if st.Preflight == nil || st.Preflight.LowMemSwapProtected {
			t.Fatalf("expected 980MB VPS not to trigger LowMemSwapProtected, got %+v", st.Preflight)
		}
	})

	t.Run("512MB VPS triggers gentle low-mem swap protection warning", func(t *testing.T) {
		st := runScenario(t, 512*1024, true)
		if st.Preflight == nil || !st.Preflight.LowMemSwapProtected {
			t.Fatalf("expected 512MB VPS to trigger LowMemSwapProtected, got %+v", st.Preflight)
		}
	})
}

func strconvItoa(v int) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestComputeNodeVPSHandlerRBACAndSameOrigin(t *testing.T) {
	newPanel := func(creds *PairingCache) *WebPanelServer {
		app := &AppController{}
		if creds != nil {
			app.mu.Lock()
			app.creds = creds
			app.routerIP = creds.RouterIP
			app.routerPort = creds.RouterPort
			app.mu.Unlock()
		}
		wp := &WebPanelServer{app: app}
		wp.computeVPS = newComputeNodeVPSDeployEngineWithDeps(computeNodeVPSDeployDeps{})
		return wp
	}

	makeReq := func(body string, origin string) *http.Request {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18619/api/compute-node/vps/start", bytes.NewBufferString(body))
		req.RemoteAddr = "127.0.0.1:54321"
		req.Host = "127.0.0.1:18619"
		req.Header.Set("Content-Type", "application/json")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		return req
	}

	t.Run("rejects cross-origin request with 403", func(t *testing.T) {
		wp := newPanel(&PairingCache{RouterIP: "192.168.103.1", McpToken: "tok", Role: "admin"})
		rr := httptest.NewRecorder()
		wp.handleComputeNodeVPSStart(rr, makeReq(`{"host":"198.51.100.1","password":"x"}`, "https://evil.example"))
		if rr.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for cross-origin, got %d", rr.Code)
		}
	})

	t.Run("rejects unpaired helper with 401", func(t *testing.T) {
		wp := newPanel(nil)
		rr := httptest.NewRecorder()
		wp.handleComputeNodeVPSStart(rr, makeReq(`{"host":"198.51.100.1","password":"x"}`, "http://127.0.0.1:18619"))
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 when unpaired, got %d body=%s", rr.Code, rr.Body.String())
		}
	})

	t.Run("rejects readonly member with 403 FORBIDDEN_READONLY", func(t *testing.T) {
		wp := newPanel(&PairingCache{RouterIP: "192.168.103.1", McpToken: "tok", Role: "member"})
		rr := httptest.NewRecorder()
		wp.handleComputeNodeVPSStart(rr, makeReq(`{"host":"198.51.100.1","password":"x"}`, "http://127.0.0.1:18619"))
		if rr.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for readonly member, got %d body=%s", rr.Code, rr.Body.String())
		}
		var out map[string]any
		_ = json.Unmarshal(rr.Body.Bytes(), &out)
		if out["code"] != "FORBIDDEN_READONLY" {
			t.Fatalf("expected code FORBIDDEN_READONLY, got %+v", out)
		}
	})

	t.Run("rejects invalid install_clis payload with 400", func(t *testing.T) {
		wp := newPanel(&PairingCache{RouterIP: "192.168.103.1", McpToken: "tok", Role: "admin"})
		rr := httptest.NewRecorder()
		wp.handleComputeNodeVPSStart(rr, makeReq(`{"host":"198.51.100.1","password":"x","install_clis":["claude;id"]}`, "http://127.0.0.1:18619"))
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for invalid install_clis, got %d body=%s", rr.Code, rr.Body.String())
		}
	})

	t.Run("pipeline installs selected AI CLIs and reports installed_clis without leaking secrets", func(t *testing.T) {
		var mu sync.Mutex
		var ranCLIInstall bool
		routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/ai-bus/compute-node/linux-onboarding":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok":                          true,
					"pair_code":                   "PAIR-CLI-8888",
					"router_url":                  "http://10.126.126.1",
					"install_script_url":          computeVPSDefaultInstallScriptURL,
					"install_script_fallback_url": computeVPSDefaultInstallScriptFallbackURL,
				})
			case "/api/ai-bus/status":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok": true,
					"nodes": []map[string]any{{
						"node_id":     "node-cli-01",
						"device_name": "CLI-Node",
						"os":          "linux",
						"online":      true,
					}},
				})
			default:
				http.NotFound(w, r)
			}
		}))
		defer routerSrv.Close()

		runner := &fakeComputeSSHRunner{
			onRun: func(cmd string) (string, string, error) {
				if strings.Contains(cmd, "uname -s") {
					return "OS=Linux\nARCH=x86_64\nMEM_KB=1048576\nSWAP_KB=2097152\n", "", nil
				}
				if strings.Contains(cmd, "npm install -g") {
					mu.Lock()
					ranCLIInstall = true
					mu.Unlock()
					return "[CLI] 检测到 Node.js v20.19.0，已满足 >= 20 要求\n[CLI_OK] claude /usr/bin/claude\n[CLI_OK] codex /usr/bin/codex", "", nil
				}
				return "[4/4] ok", "", nil
			},
		}
		eng := newComputeNodeVPSDeployEngineWithDeps(computeNodeVPSDeployDeps{
			getRouterConn: func() (vpsRouterConnInfo, error) {
				return vpsRouterConnInfo{BaseURL: routerSrv.URL, Token: "tok-cli-secret", RouterIP: "192.168.103.1"}, nil
			},
			dialSSH: func(ctx context.Context, host string, port int, username, authType string, password, privateKey []byte) (vpsSSHRunner, error) {
				return runner, nil
			},
			statusPollStep: 10 * time.Millisecond,
			statusPollMax:  2,
		})
		_, already, err := eng.Start(ComputeNodeVPSStartRequest{
			Host:        "198.51.100.88",
			Port:        22,
			Username:    "root",
			Password:    "MyPass#999",
			NodeName:    "CLI-Node",
			InstallCLIs: []string{"claude", "codex"},
		})
		if err != nil || already {
			t.Fatalf("Start failed: already=%v err=%v", already, err)
		}
		deadline := time.Now().Add(3 * time.Second)
		var st ComputeNodeVPSStatus
		for time.Now().Before(deadline) {
			st = eng.Status()
			if st.State == computeVPSStateDone || st.State == computeVPSStateError {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if st.State != computeVPSStateDone || st.TotalSteps != 5 {
			t.Fatalf("expected done with 5 total steps, got %+v", st)
		}
		mu.Lock()
		didCLI := ranCLIInstall
		mu.Unlock()
		if !didCLI {
			t.Fatalf("expected CLI install command to run")
		}
		if st.Result == nil || len(st.Result.InstalledCLIs) != 2 || st.Result.InstalledCLIs[0] != "claude" || st.Result.InstalledCLIs[1] != "codex" {
			t.Fatalf("expected InstalledCLIs [claude codex], got %+v", st.Result)
		}
	})
}

func TestComputeNodeVPSFrontendContractsAndJSSyntax(t *testing.T) {
	t.Run("AI tab collapsible card, unified 1G RAM copy, and wizard/VPS linkage buttons", func(t *testing.T) {
		for _, want := range []string{
			`id="aiComputeVPSCard"`,
			`id="computeVPSDetails"`,
			`把云主机升级为 24h 远程算力节点`,
			`id="computeVPSPill">按需进阶</span>`,
			`1G 内存即可稳跑（脚本自动开启 2G Swap 保护）；3 人以上多并发建议 2G+`,
			`id="computeVPSHostInput"`,
			`id="computeVPSPortInput" value="22" placeholder="22" inputmode="numeric"`,
			`id="computeVPSPasswordInput"`,
			`id="btnToggleComputeVPSPassword"`,
			`id="computeVPSUserInput"`,
			`id="computeVPSNodeNameInput"`,
			`id="chkComputeCLIClaude"`,
			`id="chkComputeCLICodex"`,
			`id="chkComputeCLIGemini"`,
			`同时安装 Claude Code CLI`,
			`同时安装 Codex CLI`,
			`同时安装 Gemini CLI`,
			`id="btnComputeVPSStart">一键部署远程算力节点</button>`,
			`id="computeVPSAuthBox"`,
			`第 2 步 · 一键在安全舱授权 AI CLI`,
			`id="computeVPSAuthButtons"`,
			`id="computeVPSAuthLiveBox"`,
			`id="computeVPSAuthCodeInput"`,
			`id="btnComputeVPSAuthReopen"`,
			`id="btnComputeVPSAuthCancel"`,
			`id="btnComputeVPSOpenRouter" data-open-router-hash="#aiservice/models">前往路由器后台「远程算力节点」↗</button>`,
			`id="btnBwStep3UpgradeComputeNode" data-upgrade-compute-source="wizard">一键把这台云主机升级为 24h 算力节点 →</button>`,
			`id="btnVpsSuccessUpgradeComputeNode" data-upgrade-compute-source="vps">一键把这台云主机升级为 24h 算力节点 →</button>`,
			`id="btnBwStep3OpenComputeNode" data-open-router-hash="#aiservice/models"`,
			`id="btnVpsSuccessOpenComputeNode" data-open-router-hash="#aiservice/models"`,
		} {
			if !strings.Contains(panelBodyHTML, want) {
				t.Fatalf("panelBodyHTML missing expected contract fragment: %q", want)
			}
		}

		// Ensure outdated >=2GB phrasing is completely removed.
		for _, oldCopy := range []string{"建议内存 ≥2GB", "建议云主机内存 ≥ 2GB"} {
			if strings.Contains(panelBodyHTML, oldCopy) {
				t.Fatalf("outdated RAM copy %q still present in panelBodyHTML", oldCopy)
			}
		}

		// Ensure ALL CSS custom properties referenced anywhere in panelHeadCSS are defined (0 undefined CSS variables).
		reVar := regexp.MustCompile(`var\((--[a-zA-Z0-9-]+)\)`)
		for _, m := range reVar.FindAllStringSubmatch(panelHeadCSS, -1) {
			prop := m[1]
			if !strings.Contains(panelHeadCSS, prop+":") {
				t.Fatalf("undefined CSS variable %q used in panelHeadCSS", prop)
			}
		}
	})

	t.Run("embedded panel script parses cleanly with Node.js", func(t *testing.T) {
		nodePath, err := exec.LookPath("node")
		if err != nil {
			t.Skip("node not found in PATH")
		}
		reScript := regexp.MustCompile(`(?s)<script>(.*?)</script>`)
		m := reScript.FindStringSubmatch(panelScriptHTML)
		if len(m) < 2 {
			t.Fatalf("failed to extract <script> from panelScriptHTML")
		}
		cmd := exec.Command(nodePath, "-e", "new Function(require('fs').readFileSync(0,'utf8'));")
		cmd.Stdin = strings.NewReader(m[1])
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("embedded JS syntax check failed: %v\n%s", err, string(out))
		}
	})
}

func TestComputeNodeVPSEasyTierPeerRouteParsingAndAutoSwitch(t *testing.T) {
	t.Run("parses non-local private IPv4 peers and rejects Local/public/octal/injection rows", func(t *testing.T) {
		routeTable := `
+------------------+----------+-------------+---------------+-------------------+--------------+----------+------+
| ipv4             | hostname | proxy_cidrs | next_hop_ipv4 | next_hop_hostname | next_hop_lat | path_len | cost |
+------------------+----------+-------------+---------------+-------------------+--------------+----------+------+
| 10.144.144.1/24  | vps-us   |             | Local         | Local             | 0.000ms      | 0        | Local|
| 10.144.144.20/24 | CairnOS  |             | DIRECT        | CairnOS           | 145.2ms      | 1        | 1    |
| 100.64.0.9/24    | branch   |             | DIRECT        | branch            | 90.0ms       | 1        | 1    |
| 172.16.5.2/24    | lab      |             | DIRECT        | lab               | 42.0ms       | 1        | 1    |
| 192.168.123.1/24 | orig     |             | DIRECT        | orig              | 10.0ms       | 1        | 1    |
| 8.8.8.8/32       | public   |             | DIRECT        | public            | 5.0ms        | 1        | 1    |
| 127.0.0.1/32     | loopback |             | DIRECT        | loopback          | 0.1ms        | 1        | 1    |
| 010.144.144.9/24 | octal    |             | DIRECT        | octal             | 1.0ms        | 1        | 1    |
| 10.144.144.20;id | inject   |             | DIRECT        | inject            | 1.0ms        | 1        | 1    |
| 10.144.144.20/24 | dup      |             | DIRECT        | dup               | 145.2ms      | 1        | 1    |
+------------------+----------+-------------+---------------+-------------------+--------------+----------+------+
`
		got := parseEasyTierPeerIPv4sFromRoute(routeTable, "192.168.123.1")
		want := []string{"10.144.144.20", "100.64.0.9", "172.16.5.2"}
		if len(got) != len(want) {
			t.Fatalf("expected peers %v, got %v", want, got)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("peer[%d]: want %q, got %q", i, want[i], got[i])
			}
		}
	})

	t.Run("validates CairnOS /api/session signature strictly to prevent SSRF", func(t *testing.T) {
		validBodies := []string{
			`{"authenticated":false,"needs_onboarding":false,"version":"1.0.12"}`,
			`{"capabilities":["ai-bus"],"model":"TR3600"}`,
			`{"authenticated":true,"version":"1.0.12"}`,
			`{"auth_enabled":true}`,
		}
		for _, b := range validBodies {
			if !isValidCairnOSSessionJSON(b) {
				t.Fatalf("expected valid CairnOS session JSON: %s", b)
			}
		}
		invalidBodies := []string{
			``,
			`<html><body>hello</body></html>`,
			`{"version":"1.0"}`,
			`{"status":"ok"}`,
			`not-json`,
			`[]`,
		}
		for _, b := range invalidBodies {
			if isValidCairnOSSessionJSON(b) {
				t.Fatalf("expected invalid CairnOS session JSON to be rejected: %s", b)
			}
		}
	})

	t.Run("inherits non-default port and preserves scheme in candidate URL", func(t *testing.T) {
		u1, ok := buildPeerRouterCandidateURL("http://192.168.123.1", "10.144.144.20")
		if !ok || u1 != "http://10.144.144.20" {
			t.Fatalf("expected http://10.144.144.20, got %q ok=%v", u1, ok)
		}
		u2, ok := buildPeerRouterCandidateURL("http://192.168.123.1:8080", "10.144.144.20")
		if !ok || u2 != "http://10.144.144.20:8080" {
			t.Fatalf("expected http://10.144.144.20:8080, got %q ok=%v", u2, ok)
		}
		u3, ok := buildPeerRouterCandidateURL("https://192.168.123.1", "10.144.144.20")
		if !ok || u3 != "https://10.144.144.20" {
			t.Fatalf("expected https://10.144.144.20, got %q ok=%v", u3, ok)
		}
		if _, ok := buildPeerRouterCandidateURL("http://192.168.123.1", "8.8.8.8"); ok {
			t.Fatalf("public IP must be rejected")
		}
	})

	t.Run("pipeline switches --router to verified EasyTier tunnel peer when LAN IP is unreachable", func(t *testing.T) {
		routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/ai-bus/compute-node/linux-onboarding":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok":                          true,
					"pair_code":                   "PAIR-TUN-2026",
					"router_url":                  "http://192.168.123.1",
					"mesh_enabled":                false,
					"install_script_url":          computeVPSDefaultInstallScriptURL,
					"install_script_fallback_url": computeVPSDefaultInstallScriptFallbackURL,
				})
			case "/api/ai-bus/status":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok": true,
					"nodes": []map[string]any{{
						"node_id":     "node-tun-01",
						"device_name": "US-West-VPS",
						"os":          "linux",
						"online":      true,
					}},
				})
			default:
				http.NotFound(w, r)
			}
		}))
		defer routerSrv.Close()

		var capturedInstallCmd string
		runner := &fakeComputeSSHRunner{
			onRun: func(cmd string) (string, string, error) {
				if strings.Contains(cmd, "uname -s") {
					return "OS=Linux\nARCH=x86_64\nMEM_KB=1048576\nSWAP_KB=2097152\n", "", nil
				}
				if strings.Contains(cmd, "192.168.123.1/api/session") {
					return "\n__CAIRN_HTTP_CODE__=000\n", "", nil
				}
				if strings.Contains(cmd, "easytier-cli") && strings.Contains(cmd, "route") {
					return "| ipv4 | hostname | cost |\n| 10.144.144.1/24 | vps | Local |\n| 10.144.144.19/24 | rogue | 1 |\n| 10.144.144.20/24 | router | 1 |\n", "", nil
				}
				if strings.Contains(cmd, "10.144.144.19/api/session") {
					// Non-CairnOS service must NOT be selected!
					return `{"hello":"world"}` + "\n__CAIRN_HTTP_CODE__=200\n", "", nil
				}
				if strings.Contains(cmd, "10.144.144.20/api/session") {
					return `{"authenticated":false,"needs_onboarding":false,"version":"1.0.12","model":"TR3600"}` + "\n__CAIRN_HTTP_CODE__=200\n", "", nil
				}
				if strings.Contains(cmd, "cairn-compute-install") {
					capturedInstallCmd = cmd
					return "[1/4] 下载\n[2/4] 校验\n[3/4] 安装\n[4/4] 配对完成\n", "", nil
				}
				return "", "", nil
			},
		}

		eng := newComputeNodeVPSDeployEngineWithDeps(computeNodeVPSDeployDeps{
			getRouterConn: func() (vpsRouterConnInfo, error) {
				return vpsRouterConnInfo{BaseURL: routerSrv.URL, Token: "tok-tun-secret", RouterIP: "192.168.123.1"}, nil
			},
			dialSSH: func(ctx context.Context, host string, port int, username, authType string, password, privateKey []byte) (vpsSSHRunner, error) {
				return runner, nil
			},
			statusPollStep: 10 * time.Millisecond,
			statusPollMax:  2,
		})

		_, already, err := eng.Start(ComputeNodeVPSStartRequest{
			Host:     "154.64.237.201",
			Port:     24186,
			Username: "root",
			Password: "TestPassword#1",
			NodeName: "US-West-VPS",
		})
		if err != nil || already {
			t.Fatalf("Start failed: already=%v err=%v", already, err)
		}

		deadline := time.Now().Add(3 * time.Second)
		var st ComputeNodeVPSStatus
		for time.Now().Before(deadline) {
			st = eng.Status()
			if st.State == computeVPSStateDone || st.State == computeVPSStateError {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if st.State != computeVPSStateDone {
			t.Fatalf("expected done, got %+v", st)
		}
		if !strings.Contains(capturedInstallCmd, "--router 'http://10.144.144.20'") {
			t.Fatalf("expected installCmd to switch --router to http://10.144.144.20, got:\n%s", capturedInstallCmd)
		}
		if strings.Contains(capturedInstallCmd, "10.144.144.19") {
			t.Fatalf("must never send pair_code to unverified peer 10.144.144.19")
		}
		if st.Result == nil || st.Result.RouterURL != "http://10.144.144.20" {
			t.Fatalf("expected result RouterURL http://10.144.144.20, got %+v", st.Result)
		}
		foundSwitchLog := false
		for _, l := range st.Logs {
			if strings.Contains(l, "检测到路由器加密直连隧道地址 http://10.144.144.20 可达，自动切换为隧道直连配对") {
				foundSwitchLog = true
				break
			}
		}
		if !foundSwitchLog {
			t.Fatalf("expected tunnel switch log line, got logs: %v", st.Logs)
		}
	})
}

type fakeStreamingComputeSSHRunner struct {
	mu          sync.Mutex
	onRun       func(ctx context.Context, cmd string) (string, string, error)
	onRunStream func(ctx context.Context, cmd string, onLine func(string)) (string, string, error)
}

func (f *fakeStreamingComputeSSHRunner) Run(ctx context.Context, cmd string) (string, string, error) {
	if f.onRun != nil {
		return f.onRun(ctx, cmd)
	}
	return "", "", nil
}

func (f *fakeStreamingComputeSSHRunner) RunStreaming(ctx context.Context, cmd string, onLine func(string)) (string, string, error) {
	if f.onRunStream != nil {
		return f.onRunStream(ctx, cmd, onLine)
	}
	return f.Run(ctx, cmd)
}

func (f *fakeStreamingComputeSSHRunner) Close() error { return nil }

func TestComputeNodeVPSStreamingLogsRealtimeAndRedacted(t *testing.T) {
	const (
		secPass   = "StreamPass!2026"
		secTok    = "tok_stream_secret_xyz"
		secPair   = "PAIR-STRM-4455"
		secMesh   = "MeshSecretStream99"
	)

	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/ai-bus/compute-node/linux-onboarding":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":                          true,
				"pair_code":                   secPair,
				"router_url":                  "http://10.144.144.20",
				"mesh_enabled":                true,
				"mesh_network_name":           "cairn-mesh",
				"mesh_network_secret":         secMesh,
				"install_script_url":          computeVPSDefaultInstallScriptURL,
				"install_script_fallback_url": computeVPSDefaultInstallScriptFallbackURL,
			})
		case "/api/ai-bus/status":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":    true,
				"nodes": []map[string]any{{"node_id": "n-1", "device_name": "StreamNode", "os": "linux", "online": true}},
			})
		}
	}))
	defer routerSrv.Close()

	firstLineEmitted := make(chan struct{})
	releaseInstall := make(chan struct{})

	runner := &fakeStreamingComputeSSHRunner{
		onRun: func(ctx context.Context, cmd string) (string, string, error) {
			if strings.Contains(cmd, "uname -s") {
				return "OS=Linux\nARCH=x86_64\nMEM_KB=2097152\nSWAP_KB=0\n", "", nil
			}
			if strings.Contains(cmd, "10.144.144.20/api/session") {
				return `{"authenticated":true,"version":"1.0.12"}` + "\n__CAIRN_HTTP_CODE__=200\n", "", nil
			}
			return "", "", nil
		},
		onRunStream: func(ctx context.Context, cmd string, onLine func(string)) (string, string, error) {
			if onLine != nil {
				onLine("[1/4] 下载 cairn-compute-agent pair=" + secPair + " pw=" + secPass)
				close(firstLineEmitted)
				<-releaseInstall
				onLine("[4/4] 配对完成 Bearer " + secTok + " mesh=" + secMesh)
			}
			return "[1/4] ok\n[4/4] ok", "", nil
		},
	}

	eng := newComputeNodeVPSDeployEngineWithDeps(computeNodeVPSDeployDeps{
		getRouterConn: func() (vpsRouterConnInfo, error) {
			return vpsRouterConnInfo{BaseURL: routerSrv.URL, Token: secTok, RouterIP: "10.144.144.20"}, nil
		},
		dialSSH: func(ctx context.Context, host string, port int, username, authType string, password, privateKey []byte) (vpsSSHRunner, error) {
			return runner, nil
		},
		statusPollStep: 10 * time.Millisecond,
		statusPollMax:  2,
	})

	_, already, err := eng.Start(ComputeNodeVPSStartRequest{
		Host:     "198.51.100.77",
		Port:     22,
		Username: "root",
		Password: secPass,
		NodeName: "StreamNode",
	})
	if err != nil || already {
		t.Fatalf("Start failed: already=%v err=%v", already, err)
	}

	// Verify real-time log line is visible BEFORE Step 3 finishes!
	select {
	case <-firstLineEmitted:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for first streaming log line")
	}
	midStatus := eng.Status()
	if midStatus.State != computeVPSStateRunning || midStatus.Step != 3 {
		t.Fatalf("expected running at step 3 while install is in flight, got %+v", midStatus)
	}
	midLogsJoined := strings.Join(midStatus.Logs, "\n")
	if !strings.Contains(midLogsJoined, "[1/4] 下载 cairn-compute-agent") {
		t.Fatalf("expected real-time streamed line in mid-flight status logs, got: %v", midStatus.Logs)
	}
	for _, sec := range []string{secPass, secPair, secTok, secMesh} {
		if strings.Contains(midLogsJoined, sec) {
			t.Fatalf("SECURITY VIOLATION: secret %q leaked in mid-flight streaming logs: %s", sec, midLogsJoined)
		}
	}

	close(releaseInstall)
	deadline := time.Now().Add(3 * time.Second)
	var finalSt ComputeNodeVPSStatus
	for time.Now().Before(deadline) {
		finalSt = eng.Status()
		if finalSt.State == computeVPSStateDone || finalSt.State == computeVPSStateError {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if finalSt.State != computeVPSStateDone {
		t.Fatalf("expected done, got %+v", finalSt)
	}
	rawJSON, _ := json.Marshal(finalSt)
	for _, sec := range []string{secPass, secPair, secTok, secMesh} {
		if strings.Contains(string(rawJSON), sec) {
			t.Fatalf("SECURITY VIOLATION: secret %q leaked in final status JSON: %s", sec, string(rawJSON))
		}
	}
}

func startTestLocalSSHServer(t *testing.T, onExec func(cmd string, ch ssh.Channel), onKeepalive func()) (string, func()) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatalf("NewSignerFromKey: %v", err)
	}
	srvCfg := &ssh.ServerConfig{
		NoClientAuth: true,
	}
	srvCfg.AddHostKey(signer)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}

	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				select {
				case <-stop:
					return
				default:
					return
				}
			}
			wg.Add(1)
			go func(c net.Conn) {
				defer wg.Done()
				defer c.Close()
				sConn, chans, reqs, err := ssh.NewServerConn(c, srvCfg)
				if err != nil {
					return
				}
				defer sConn.Close()
				go func() {
					for req := range reqs {
						if req.Type == "keepalive@openssh.com" && onKeepalive != nil {
							onKeepalive()
						}
						if req.WantReply {
							_ = req.Reply(true, nil)
						}
					}
				}()
				for newCh := range chans {
					if newCh.ChannelType() != "session" {
						_ = newCh.Reject(ssh.UnknownChannelType, "unsupported")
						continue
					}
					ch, chReqs, err := newCh.Accept()
					if err != nil {
						continue
					}
					go func(ch ssh.Channel, chReqs <-chan *ssh.Request) {
						defer ch.Close()
						for req := range chReqs {
							switch req.Type {
							case "exec":
								var payload struct{ Cmd string }
								_ = ssh.Unmarshal(req.Payload, &payload)
								_ = req.Reply(true, nil)
								if onExec != nil {
									onExec(payload.Cmd, ch)
								}
								return
							case "signal":
								if req.WantReply {
									_ = req.Reply(true, nil)
								}
							default:
								if req.WantReply {
									_ = req.Reply(false, nil)
								}
							}
						}
					}(ch, chReqs)
				}
			}(conn)
		}
	}()

	cleanup := func() {
		close(stop)
		_ = ln.Close()
		wg.Wait()
	}
	return ln.Addr().String(), cleanup
}

func TestRealVPSSSHRunnerKeepaliveStreamingAndNonBlockingTimeout(t *testing.T) {
	var kaCount atomic.Int32
	blockCh := make(chan struct{})
	addr, cleanup := startTestLocalSSHServer(t, func(cmd string, ch ssh.Channel) {
		if strings.Contains(cmd, "stream-ok") {
			_, _ = fmt.Fprint(ch, "[1/4] line-one\n[2/4] line-two\r\n")
			_, _ = fmt.Fprint(ch.Stderr(), "[stderr] warn-line\n")
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
			return
		}
		// Simulate a hung remote command that ignores SIGKILL and never returns
		<-blockCh
	}, func() {
		kaCount.Add(1)
	})
	defer func() {
		close(blockCh)
		cleanup()
	}()

	rawConn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial local ssh: %v", err)
	}
	c, chans, reqs, err := ssh.NewClientConn(rawConn, addr, &ssh.ClientConfig{
		User:            "root",
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         2 * time.Second,
	})
	if err != nil {
		_ = rawConn.Close()
		t.Fatalf("ssh.NewClientConn: %v", err)
	}
	runner := &realVPSSSHRunner{
		client:            ssh.NewClient(c, chans, reqs),
		rawConn:           rawConn,
		stopKA:            make(chan struct{}),
		kaDone:            make(chan struct{}),
		keepaliveInterval: 40 * time.Millisecond,
		closeGraceTimeout: 120 * time.Millisecond,
	}
	go runner.keepaliveLoop()

	// 1. Verify streaming lines are delivered in real time for both stdout & stderr.
	var streamed []string
	out, errOut, runErr := runner.RunStreaming(context.Background(), "stream-ok", func(line string) {
		streamed = append(streamed, line)
	})
	if runErr != nil {
		t.Fatalf("RunStreaming stream-ok failed: %v", runErr)
	}
	if !strings.Contains(out, "[1/4] line-one") || !strings.Contains(errOut, "[stderr] warn-line") {
		t.Fatalf("unexpected stdout=%q stderr=%q", out, errOut)
	}
	joined := strings.Join(streamed, "|")
	for _, want := range []string{"[1/4] line-one", "[2/4] line-two", "[stderr] warn-line"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected streamed lines to contain %q, got %v", want, streamed)
		}
	}

	// 2. Verify keepalive requests are actively sent.
	kaDeadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(kaDeadline) && kaCount.Load() < 1 {
		time.Sleep(15 * time.Millisecond)
	}
	if kaCount.Load() < 1 {
		t.Fatalf("expected at least 1 SSH keepalive request, got 0")
	}

	// 3. Verify timeout on a hung command returns promptly (never deadlocks) and tears down socket.
	hangCtx, hangCancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer hangCancel()
	start := time.Now()
	_, _, hangErr := runner.RunStreaming(hangCtx, "hang-forever", nil)
	elapsed := time.Since(start)
	if !errors.Is(hangErr, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded, got %v", hangErr)
	}
	if elapsed > 1500*time.Millisecond {
		t.Fatalf("timeout took too long (%v), possible deadlock on hung SSH session", elapsed)
	}

	// 4. Verify Close() exits keepalive goroutine cleanly (no goroutine leak).
	_ = runner.Close()
	select {
	case <-runner.kaDone:
	case <-time.After(1 * time.Second):
		t.Fatalf("keepalive goroutine did not exit after Close()")
	}
}

func TestComputeNodeVPSDeploy_AutoInstallAIServicePlugin(t *testing.T) {
	runScenario := func(
		t *testing.T,
		pluginsList []map[string]any,
		installHandler func(w http.ResponseWriter, r *http.Request),
		startErrMsg string,
	) (st ComputeNodeVPSStatus, listCalls, installCalls, startCalls int, installHadAuth bool, installAppID, installSourceID string) {
		t.Helper()
		var mu sync.Mutex
		var pollCount int

		routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/mcp":
				var rpcReq struct {
					ID     any `json:"id"`
					Params struct {
						Name      string         `json:"name"`
						Arguments map[string]any `json:"arguments"`
					} `json:"params"`
				}
				_ = json.NewDecoder(r.Body).Decode(&rpcReq)
				switch rpcReq.Params.Name {
				case "list_plugins":
					mu.Lock()
					listCalls++
					mu.Unlock()
					payloadBytes, _ := json.Marshal(map[string]any{
						"ok":      true,
						"count":   len(pluginsList),
						"plugins": pluginsList,
					})
					_ = json.NewEncoder(w).Encode(map[string]any{
						"jsonrpc": "2.0",
						"id":      rpcReq.ID,
						"result": map[string]any{
							"content": []map[string]any{
								{"type": "text", "text": string(payloadBytes)},
							},
						},
					})
				case "set_plugin_state":
					mu.Lock()
					startCalls++
					mu.Unlock()
					if startErrMsg != "" {
						_ = json.NewEncoder(w).Encode(map[string]any{
							"jsonrpc": "2.0",
							"id":      rpcReq.ID,
							"result": map[string]any{
								"isError": true,
								"content": []map[string]any{
									{"type": "text", "text": startErrMsg},
								},
							},
						})
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{
						"jsonrpc": "2.0",
						"id":      rpcReq.ID,
						"result": map[string]any{
							"content": []map[string]any{
								{"type": "text", "text": `{"ok":true,"action":"start"}`},
							},
						},
					})
				default:
					http.Error(w, "unexpected mcp tool", http.StatusBadRequest)
				}
			case "/api/plugins/catalog/install":
				mu.Lock()
				installCalls++
				if strings.TrimSpace(r.Header.Get("Authorization")) != "" {
					installHadAuth = true
				}
				var body struct {
					AppID    string `json:"app_id"`
					SourceID string `json:"source_id"`
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				installAppID = body.AppID
				installSourceID = body.SourceID
				mu.Unlock()
				if installHandler != nil {
					installHandler(w, r)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok":     true,
					"plugin": map[string]any{"id": "ai-service", "running": false},
				})
			case "/api/ai-bus/compute-node/linux-onboarding":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok":                          true,
					"pair_code":                   "PAIR-AUTO-AI-001",
					"router_url":                  "http://10.126.126.1",
					"install_script_url":          computeVPSDefaultInstallScriptURL,
					"install_script_fallback_url": computeVPSDefaultInstallScriptFallbackURL,
				})
			case "/api/ai-bus/status":
				mu.Lock()
				pollCount++
				cur := pollCount
				mu.Unlock()
				if cur == 1 {
					_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "nodes": []any{}})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok": true,
					"nodes": []map[string]any{{
						"node_id":     "node-auto-ai-01",
						"device_name": "AutoAI-Node",
						"os":          "linux",
						"online":      true,
					}},
				})
			default:
				http.NotFound(w, r)
			}
		}))
		defer routerSrv.Close()

		engine := newComputeNodeVPSDeployEngineWithDeps(computeNodeVPSDeployDeps{
			getRouterConn: func() (vpsRouterConnInfo, error) {
				return vpsRouterConnInfo{
					BaseURL: routerSrv.URL,
					McpURL:  routerSrv.URL + "/mcp",
					Token:   "secret-admin-tok-999",
				}, nil
			},
			httpClient:              routerSrv.Client(),
			aiServiceInstallTimeout: 5 * time.Second,
			statusPollStep:          10 * time.Millisecond,
			statusPollMax:           5,
			dialSSH: func(ctx context.Context, host string, port int, username, authType string, password, privateKey []byte) (vpsSSHRunner, error) {
				return &fakeComputeSSHRunner{
					onRun: func(cmd string) (string, string, error) {
						if strings.Contains(cmd, "uname -s") {
							return "OS=Linux\nARCH=x86_64\nMEM_KB=2048000\nSWAP_KB=0\n", "", nil
						}
						return "JSON_REPORT={\"ok\":true,\"node_id\":\"node-auto-ai-01\"}\n", "", nil
					},
				}, nil
			},
		})

		if _, already, err := engine.Start(ComputeNodeVPSStartRequest{
			Host:     "198.51.100.88",
			Port:     22,
			Username: "root",
			Password: "vps-secret-password-888",
		}); err != nil || already {
			t.Fatalf("engine.Start failed: already=%v err=%v", already, err)
		}

		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			st = engine.Status()
			if st.State == computeVPSStateDone || st.State == computeVPSStateError {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		mu.Lock()
		defer mu.Unlock()
		return st, listCalls, installCalls, startCalls, installHadAuth, installAppID, installSourceID
	}

	t.Run("not installed auto-installs from official catalog and starts without Authorization header", func(t *testing.T) {
		st, listCalls, installCalls, startCalls, hadAuth, appID, srcID := runScenario(t, []map[string]any{}, nil, "")
		if st.State != computeVPSStateDone || !st.OK {
			t.Fatalf("expected deploy done, got state=%s err=%s logs=%v", st.State, st.ErrorDetail, st.Logs)
		}
		if listCalls != 1 || installCalls != 1 || startCalls != 1 {
			t.Fatalf("expected list=1 install=1 start=1, got list=%d install=%d start=%d", listCalls, installCalls, startCalls)
		}
		if hadAuth {
			t.Fatalf("catalog install request must omit Authorization header so lan_open routers accept it")
		}
		if appID != "ai-service" || srcID != "official" {
			t.Fatalf("expected app_id=ai-service source_id=official, got app_id=%q source_id=%q", appID, srcID)
		}
		logs := strings.Join(st.Logs, "\n")
		if !strings.Contains(logs, "检测到路由器尚未安装 AI 服务核心插件，正在自动安装并启用") || !strings.Contains(logs, "AI 服务核心插件已自动安装并启用") {
			t.Fatalf("expected auto-install logs, got: %s", logs)
		}
		if strings.Contains(logs, "secret-admin-tok-999") || strings.Contains(logs, "vps-secret-password-888") {
			t.Fatalf("secret leaked in logs: %s", logs)
		}
	})

	t.Run("installed but stopped auto-starts via MCP without calling catalog install", func(t *testing.T) {
		st, listCalls, installCalls, startCalls, _, _, _ := runScenario(t, []map[string]any{
			{"id": "ai-service", "running": false},
		}, nil, "")
		if st.State != computeVPSStateDone || !st.OK {
			t.Fatalf("expected deploy done, got state=%s err=%s", st.State, st.ErrorDetail)
		}
		if listCalls != 1 || installCalls != 0 || startCalls != 1 {
			t.Fatalf("expected list=1 install=0 start=1, got list=%d install=%d start=%d", listCalls, installCalls, startCalls)
		}
		logs := strings.Join(st.Logs, "\n")
		if !strings.Contains(logs, "AI 服务核心插件已自动启用") {
			t.Fatalf("expected auto-start log, got: %s", logs)
		}
	})

	t.Run("already installed and running skips install and start", func(t *testing.T) {
		st, listCalls, installCalls, startCalls, _, _, _ := runScenario(t, []map[string]any{
			{"id": "ai-service", "running": true},
		}, nil, "")
		if st.State != computeVPSStateDone || !st.OK {
			t.Fatalf("expected deploy done, got state=%s err=%s", st.State, st.ErrorDetail)
		}
		if listCalls != 1 || installCalls != 0 || startCalls != 0 {
			t.Fatalf("expected list=1 install=0 start=0, got list=%d install=%d start=%d", listCalls, installCalls, startCalls)
		}
	})

	t.Run("install failure logs gentle hint and never blocks compute node deployment", func(t *testing.T) {
		st, listCalls, installCalls, startCalls, _, _, _ := runScenario(t, []map[string]any{}, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "未登录或会话已过期"})
		}, "")
		if st.State != computeVPSStateDone || !st.OK {
			t.Fatalf("install failure must not block deployment, got state=%s err=%s", st.State, st.ErrorDetail)
		}
		if listCalls != 1 || installCalls != 1 || startCalls != 0 {
			t.Fatalf("expected list=1 install=1 start=0, got list=%d install=%d start=%d", listCalls, installCalls, startCalls)
		}
		logs := strings.Join(st.Logs, "\n")
		if !strings.Contains(logs, "不影响本次算力节点部署") {
			t.Fatalf("expected gentle non-blocking hint in logs, got: %s", logs)
		}
	})

	t.Run("guide_only HTTP 200 response does not falsely claim installed or call start", func(t *testing.T) {
		st, listCalls, installCalls, startCalls, _, _, _ := runScenario(t, []map[string]any{}, func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":      true,
				"status":  "guide_only",
				"reason":  "no_source",
				"message": "当前目录为内置兜底清单，暂未获取到在线包",
			})
		}, "")
		if st.State != computeVPSStateDone || !st.OK {
			t.Fatalf("guide_only must not block deployment, got state=%s err=%s", st.State, st.ErrorDetail)
		}
		if listCalls != 1 || installCalls != 1 || startCalls != 0 {
			t.Fatalf("expected list=1 install=1 start=0 on guide_only, got list=%d install=%d start=%d", listCalls, installCalls, startCalls)
		}
		logs := strings.Join(st.Logs, "\n")
		if !strings.Contains(logs, "不影响本次算力节点部署") || strings.Contains(logs, "AI 服务核心插件已安装") || strings.Contains(logs, "AI 服务核心插件已自动安装") {
			t.Fatalf("guide_only log should gently warn without falsely claiming installed, got: %s", logs)
		}
	})
}
