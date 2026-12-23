package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

func locateBashExecutable() string {
	if runtime.GOOS == "windows" {
		for _, cand := range []string{
			`C:\Program Files\Git\bin\bash.exe`,
			`C:\Program Files\Git\usr\bin\bash.exe`,
		} {
			if st, err := os.Stat(cand); err == nil && !st.IsDir() {
				return cand
			}
		}
	}
	if p, err := exec.LookPath("bash"); err == nil {
		return p
	}
	return ""
}

func installerScriptPath(t *testing.T) string {
	t.Helper()
	p, err := filepath.Abs(filepath.Join("..", "..", "..", "scripts", "install-compute-agent.sh"))
	if err != nil {
		t.Fatalf("resolve installer script path: %v", err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("installer script not found at %s: %v", p, err)
	}
	return p
}

func toBashPath(p string) string {
	return filepath.ToSlash(p)
}

func TestInstallComputeAgentScriptBash32Compatibility(t *testing.T) {
	raw, err := os.ReadFile(installerScriptPath(t))
	if err != nil {
		t.Fatalf("read script: %v", err)
	}
	text := string(raw)

	forbidden := []struct {
		name string
		re   *regexp.Regexp
	}{
		{"lowercase-expansion", regexp.MustCompile(`\$\{[A-Za-z0-9_]+,,\}`)},
		{"uppercase-expansion", regexp.MustCompile(`\$\{[A-Za-z0-9_]+\^\^\}`)},
		{"associative-array", regexp.MustCompile(`\bdeclare\s+-A\b`)},
		{"mapfile", regexp.MustCompile(`\b(mapfile|readarray)\b`)},
		{"pipe-amp", regexp.MustCompile(`\|&`)},
	}
	for _, f := range forbidden {
		if f.re.MatchString(text) {
			t.Fatalf("install-compute-agent.sh uses non-Bash-3.2 construct %s", f.name)
		}
	}
}

func TestInstallComputeAgentScriptSyntaxAndBehavior(t *testing.T) {
	bashExe := locateBashExecutable()
	if bashExe == "" {
		t.Skip("bash not available on this host")
	}

	scriptPath := toBashPath(installerScriptPath(t))

	// 1. bash -n syntax check
	if out, err := exec.Command(bashExe, "-n", scriptPath).CombinedOutput(); err != nil {
		t.Fatalf("bash -n failed: %v\n%s", err, string(out))
	}

	tmpDir := t.TempDir()
	lowMemFile := filepath.Join(tmpDir, "meminfo_low")
	highMemFile := filepath.Join(tmpDir, "meminfo_high")
	emptySwapFile := filepath.Join(tmpDir, "swaps_empty")
	activeSwapFile := filepath.Join(tmpDir, "swaps_active")

	_ = os.WriteFile(lowMemFile, []byte("MemTotal:        1048576 kB\nMemFree:          200000 kB\n"), 0600)
	_ = os.WriteFile(highMemFile, []byte("MemTotal:        4194304 kB\nMemFree:         2000000 kB\n"), 0600)
	_ = os.WriteFile(emptySwapFile, []byte("Filename\t\t\t\tType\t\tSize\t\tUsed\t\tPriority\n"), 0600)
	_ = os.WriteFile(activeSwapFile, []byte("Filename\t\t\t\tType\t\tSize\t\tUsed\t\tPriority\n/swapfile-cairn\t\t\tfile\t\t2097148\t\t0\t\t-2\n"), 0600)

	// 2. Unit-test helper functions via sourcing with CAIRN_INSTALLER_LIB_ONLY=1
	bashTest := `
set -euo pipefail
CAIRN_INSTALLER_LIB_ONLY=1 source "` + scriptPath + `"

# Arch mapping
[[ "$(map_easytier_arch x86_64)" == "x86_64" ]]
[[ "$(map_easytier_arch amd64)" == "x86_64" ]]
[[ "$(map_easytier_arch aarch64)" == "aarch64" ]]
[[ "$(map_easytier_arch arm64)" == "aarch64" ]]

# Swap decision logic
should_create_swap linux 0 "` + toBashPath(lowMemFile) + `" "` + toBashPath(emptySwapFile) + `"
! should_create_swap linux 1000 "` + toBashPath(lowMemFile) + `" "` + toBashPath(emptySwapFile) + `"
! should_create_swap linux 0 "` + toBashPath(highMemFile) + `" "` + toBashPath(emptySwapFile) + `"
! should_create_swap linux 0 "` + toBashPath(lowMemFile) + `" "` + toBashPath(activeSwapFile) + `"
! should_create_swap darwin 0 "` + toBashPath(lowMemFile) + `" "` + toBashPath(emptySwapFile) + `"

# Mesh IP detection
mesh_out="$(printf '1: lo    inet 127.0.0.1/8 scope host lo\n2: eth0    inet 203.0.113.10/24 scope global eth0\n4: tun0    inet 10.126.126.8/24 scope global tun0\n' | detect_mesh_ip_from_lines)"
[[ "$mesh_out" == "tun0 10.126.126.8" ]]

mesh_out2="$(printf '5: easytier0    inet 100.64.0.9/24 scope global easytier0\n' | detect_mesh_ip_from_lines)"
[[ "$mesh_out2" == "easytier0 100.64.0.9" ]]

# EasyTier unit rendering (KCP + compression=none + localhost-only RPC portal + EnvironmentFile + peers)
unit="$(render_easytier_service /usr/local/bin/easytier-core /etc/cairn-compute-agent/easytier.env 1 tcp://1.2.3.4:11010 udp://5.6.7.8:11010)"
printf '%s\n' "$unit" | grep -Fq -- '--dhcp --no-listener --rpc-portal 127.0.0.1:15888 --rpc-portal-whitelist 127.0.0.1,::1 --enable-kcp-proxy --compression none'
printf '%s\n' "$unit" | grep -Fq -- 'EnvironmentFile=/etc/cairn-compute-agent/easytier.env'
printf '%s\n' "$unit" | grep -Fq -- '--peers "tcp://1.2.3.4:11010" --peers "udp://5.6.7.8:11010"'
printf '%s\n' "$unit" | grep -Fq -- 'WantedBy=multi-user.target'
`
	if out, err := exec.Command(bashExe, "-c", bashTest).CombinedOutput(); err != nil {
		t.Fatalf("bash helper unit tests failed: %v\n%s", err, string(out))
	}

	// 3. End-to-end --dry-run test with secret redaction + low-RAM swap + EasyTier mesh
	secretMesh := "super-secret-mesh-key-889900"
	secretToken := "super-secret-host-token-776655"
	secretPair := "PAIR-9988-SECRET"

	cmd := exec.Command(bashExe, scriptPath,
		"--dry-run",
		"--router", "http://10.126.126.1",
		"--token", secretToken,
		"--pair-code", secretPair,
		"--mesh-name", "cairn-office-mesh",
		"--mesh-secret", secretMesh,
		"--mesh-peers", "tcp://peer1.example.com:11010,udp://peer2.example.com:11010",
		"--mesh-peers", "tcp://peer3.example.com:11010",
	)
	cmd.Env = append(os.Environ(),
		"CAIRN_TEST_OS=linux",
		"CAIRN_TEST_ARCH=x86_64",
		"CAIRN_TEST_EUID=0",
		"CAIRN_PROC_MEMINFO="+toBashPath(lowMemFile),
		"CAIRN_PROC_SWAPS="+toBashPath(emptySwapFile),
	)
	dryOutBytes, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("--dry-run failed: %v\n%s", err, string(dryOutBytes))
	}
	dryOut := string(dryOutBytes)

	for _, leaked := range []string{secretMesh, secretToken, secretPair} {
		if strings.Contains(dryOut, leaked) {
			t.Fatalf("--dry-run output leaked plaintext secret %q:\n%s", leaked, dryOut)
		}
	}
	for _, expected := range []string{
		"[SWAP]",
		"[MESH]",
		"--dhcp --no-listener --rpc-portal 127.0.0.1:15888 --rpc-portal-whitelist 127.0.0.1,::1 --enable-kcp-proxy --compression none",
		"EnvironmentFile=/etc/cairn-compute-agent/easytier.env",
		`--peers "tcp://peer1.example.com:11010"`,
		`--peers "udp://peer2.example.com:11010"`,
		`--peers "tcp://peer3.example.com:11010"`,
	} {
		if !strings.Contains(dryOut, expected) {
			t.Fatalf("--dry-run output missing %q:\n%s", expected, dryOut)
		}
	}

	// 4. Reject malicious --mesh-peers containing quotes, spaces, percent specifiers, backslashes, or shell injection
	badPeers := []string{
		`tcp://1.2.3.4:11010" --evil`,
		`tcp://1.2.3.4:11010/foo bar`,
		`tcp://1.2.3.4:11010/%n`,
		`tcp://1.2.3.4:11010/foo\bar`,
		`tcp://1.2.3.4:11010/foo"bar`,
	}
	for _, bp := range badPeers {
		badCmd := exec.Command(bashExe, scriptPath,
			"--dry-run",
			"--mesh-name", "cairn-test",
			"--mesh-secret", "sec-123",
			"--mesh-peers", bp,
		)
		badCmd.Env = append(os.Environ(), "CAIRN_TEST_OS=linux", "CAIRN_TEST_ARCH=x86_64", "CAIRN_TEST_EUID=1000")
		if out, err := badCmd.CombinedOutput(); err == nil {
			t.Fatalf("expected malicious --mesh-peers %q to be rejected, but succeeded:\n%s", bp, string(out))
		}
	}

	// 5. Verify write_easytier_env_file escapes backslashes and double quotes for systemd EnvironmentFile=
	envOutFile := toBashPath(filepath.Join(tmpDir, "easytier.env"))
	envTest := `
set -euo pipefail
CAIRN_INSTALLER_LIB_ONLY=1 source "` + scriptPath + `"
write_easytier_env_file "` + envOutFile + `" 'net"a\b' 'sec"x\y'
cat "` + envOutFile + `"
`
	envBytes, err := exec.Command(bashExe, "-c", envTest).CombinedOutput()
	if err != nil {
		t.Fatalf("write_easytier_env_file test failed: %v\n%s", err, string(envBytes))
	}
	envContent := string(envBytes)
	if !strings.Contains(envContent, `ET_NETWORK_NAME="net\"a\\b"`) || !strings.Contains(envContent, `ET_NETWORK_SECRET="sec\"x\\y"`) {
		t.Fatalf("unexpected escaped env file content:\n%s", envContent)
	}

	// 6. Verify default COS fallback mirror, env override, off/none disable, and actual fallback download path
	fallbackTest := `
set -euo pipefail
CAIRN_INSTALLER_LIB_ONLY=1 source "` + scriptPath + `"

# Default fallback mirror
[[ "$(resolve_fallback_mirror)" == "https://cairn-test-1251061640.cos.ap-guangzhou.myqcloud.com/apps" ]]
[[ "$(resolve_explicit_mirror)" == "" ]]

# Env override
CAIRN_COMPUTE_MIRROR_URL="https://mirror.example.com/apps/"
[[ "$(resolve_fallback_mirror)" == "https://mirror.example.com/apps" ]]
CAIRN_COMPUTE_MIRROR_URL="off"
[[ "$(resolve_fallback_mirror)" == "" ]]
CAIRN_COMPUTE_MIRROR_URL="NONE"
[[ "$(resolve_fallback_mirror)" == "" ]]
unset CAIRN_COMPUTE_MIRROR_URL

# --mirror off/none disables fallback without overriding primary
MIRROR="off"; MIRROR_EXPLICIT="1"
[[ "$(resolve_fallback_mirror)" == "" ]]
[[ "$(resolve_explicit_mirror)" == "" ]]

# Explicit --mirror URL replaces primary
MIRROR="https://custom.mirror.local/apps/"; MIRROR_EXPLICIT="1"
[[ "$(resolve_explicit_mirror)" == "https://custom.mirror.local/apps" ]]
[[ "$(resolve_fallback_mirror)" == "" ]]
MIRROR=""; MIRROR_EXPLICIT="0"

# Mock curl: fail GitHub primary, succeed on COS fallback for compute-agent + SHA256SUMS.txt
# Also assert every curl download call includes --max-time to prevent indefinite hangs.
mock_tmp="$(mktemp -d)"
trap 'rm -rf "$mock_tmp"' EXIT
curl() {
  local out="" url="" has_max_time="0"
  while [[ $# -gt 0 ]]; do
    case "$1" in
      -o) out="$2"; shift 2 ;;
      http://*|https://*) url="$1"; shift ;;
      --connect-timeout) shift 2 ;;
      --max-time) has_max_time="1"; shift 2 ;;
      *) shift ;;
    esac
  done
  if [[ "$has_max_time" != "1" ]]; then
    echo "missing --max-time in curl invocation for ${url}" >&2
    return 99
  fi
  case "$url" in
    https://github.com/*) return 28 ;;
    https://cairn-test-1251061640.cos.ap-guangzhou.myqcloud.com/apps/cairn-compute-agent-linux-amd64)
      printf 'ELF-FAKE-BINARY' > "$out"
      return 0
      ;;
    https://cairn-test-1251061640.cos.ap-guangzhou.myqcloud.com/apps/SHA256SUMS.txt)
      printf '0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef  cairn-compute-agent-linux-amd64\n' > "$out"
      return 0
      ;;
    https://cairn-test-1251061640.cos.ap-guangzhou.myqcloud.com/apps/easytier-core-linux-x86_64)
      printf '#!/bin/sh\necho ELF-FAKE-EASYTIER\n' > "$out"
      return 0
      ;;
    *) return 22 ;;
  esac
}
CAIRN_OPT_EASYTIER_DIR="${mock_tmp}/no-opt-easytier"
download_compute_agent_and_sums "cairn-compute-agent-linux-amd64" "$mock_tmp" "https://github.com/getcairnos/desktop/releases/latest/download" "$DEFAULT_COS_MIRROR"
[[ "$(cat "${mock_tmp}/cairn-compute-agent-linux-amd64")" == "ELF-FAKE-BINARY" ]]
grep -Fq "cairn-compute-agent-linux-amd64" "${mock_tmp}/SHA256SUMS.txt"

# Mock EasyTier fallback to COS when /opt/easytier is absent
et_target="${mock_tmp}/easytier-core"
install_easytier_binary "x86_64" "$et_target" "$mock_tmp"
[[ -x "$et_target" ]]
grep -Fq "ELF-FAKE-EASYTIER" "$et_target"
`
	if out, err := exec.Command(bashExe, "-c", fallbackTest).CombinedOutput(); err != nil {
		t.Fatalf("COS fallback tests failed: %v\n%s", err, string(out))
	}

	// 6b. Verify /opt/easytier reuse, gh-proxy fallback order, invalid zip rejection, and --no-tun router gateway auto-fallback
	resilienceTest := `
set -euo pipefail
CAIRN_INSTALLER_LIB_ONLY=1 source "` + scriptPath + `"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

# Case 6b-1: Reuse pre-installed /opt/easytier/easytier-core & easytier-cli without calling curl
opt_dir="${work}/opt-easytier"
mkdir -p "$opt_dir"
printf '#!/bin/sh\necho OPT-CORE\n' > "${opt_dir}/easytier-core"
printf '#!/bin/sh\necho OPT-CLI\n' > "${opt_dir}/easytier-cli"
chmod +x "${opt_dir}/easytier-core" "${opt_dir}/easytier-cli"

curl() {
  echo "curl should not be called when /opt/easytier/easytier-core exists" >&2
  return 98
}
CAIRN_OPT_EASYTIER_DIR="$opt_dir"
reuse_bin_dir="${work}/reuse-bin"
mkdir -p "$reuse_bin_dir"
install_easytier_binary "x86_64" "${reuse_bin_dir}/easytier-core" "$work"
[[ -x "${reuse_bin_dir}/easytier-core" ]]
[[ -x "${reuse_bin_dir}/easytier-cli" ]]
grep -Fq "OPT-CORE" "${reuse_bin_dir}/easytier-core"
grep -Fq "OPT-CLI" "${reuse_bin_dir}/easytier-cli"

# Case 6b-2: Reject bogus non-zip response and fall back COS -> GitHub -> gh-proxy.org -> cdn.gh-proxy.com
CAIRN_OPT_EASYTIER_DIR="${work}/empty-opt"
url_log="${work}/curl_urls.log"
: > "$url_log"
curl() {
  local out="" url="" has_max_time="0"
  while [[ $# -gt 0 ]]; do
    case "$1" in
      -o) out="$2"; shift 2 ;;
      http://*|https://*) url="$1"; shift ;;
      --connect-timeout) shift 2 ;;
      --max-time) has_max_time="1"; shift 2 ;;
      *) shift ;;
    esac
  done
  [[ "$has_max_time" == "1" ]] || return 99
  printf '%s\n' "$url" >> "$url_log"
  case "$url" in
    https://cairn-test-1251061640.cos.ap-guangzhou.myqcloud.com/apps/*.zip)
      # Return corrupted non-ZIP bytes to verify is_valid_zip_file rejects it
      printf 'NOT-A-VALID-ZIP-FILE' > "$out"
      return 0
      ;;
    https://cdn.gh-proxy.com/https://github.com/EasyTier/EasyTier/releases/latest/download/easytier-core-linux-x86_64)
      printf '#!/bin/sh\necho FROM-CDN-GH-PROXY\n' > "$out"
      return 0
      ;;
    *) return 28 ;;
  esac
}
fb_bin_dir="${work}/fb-bin"
mkdir -p "$fb_bin_dir"
install_easytier_binary "x86_64" "${fb_bin_dir}/easytier-core" "$work"
grep -Fq "FROM-CDN-GH-PROXY" "${fb_bin_dir}/easytier-core"
# Verify order: COS tried before GitHub, gh-proxy.org tried before cdn.gh-proxy.com
cos_line="$(grep -n 'cairn-test-1251061640.cos.ap-guangzhou.myqcloud.com' "$url_log" | head -n 1 | cut -d: -f1)"
gh_line="$(grep -n '^https://github.com/' "$url_log" | head -n 1 | cut -d: -f1)"
gp1_line="$(grep -n '^https://gh-proxy.org/' "$url_log" | head -n 1 | cut -d: -f1)"
gp2_line="$(grep -n '^https://cdn.gh-proxy.com/' "$url_log" | head -n 1 | cut -d: -f1)"
[[ "$cos_line" -lt "$gh_line" && "$gh_line" -lt "$gp1_line" && "$gp1_line" -lt "$gp2_line" ]]

# Case 6b-3: parse_rfc1918_slash24_gateways_from_route strict RFC1918 /24 filter + preferred row ordering
route_sample='
+---------------+-------------+-----------------------------------------------------------------------+----------+
| ipv4          | hostname    | proxy_cidrs                                                           | next_hop |
+---------------+-------------+-----------------------------------------------------------------------+----------+
| 10.144.144.10 | other-node  | 10.20.30.0/24, 8.8.8.0/24, 192.168.0.0/16, 172.15.1.0/24, 100.64.0.0/24 | DIRECT |
| 10.144.144.20 | tr3600-test | 192.168.103.0/24, 172.16.5.0/24, 192.168.1.128/25, 192.168.1.5/24, 010.0.0.0/24, 192.168.010.0/24 | DIRECT |
| 10.144.144.30 | public-bad  | 47.106.123.0/24, 127.0.0.0/24, 172.32.0.0/24, 192.168.103.0/24        | DIRECT   |
+---------------+-------------+-----------------------------------------------------------------------+----------+
'
parsed_gws="$(printf '%s\n' "$route_sample" | parse_rfc1918_slash24_gateways_from_route "10.144.144.20")"
expected_gws="$(printf '192.168.103.1\n172.16.5.1\n10.20.30.1')"
[[ "$parsed_gws" == "$expected_gws" ]]

# Case 6b-4: resolve_reachable_router_url falls back to verified CairnOS LAN .1 gateway
mock_cli="${work}/mock-easytier-cli"
cat > "$mock_cli" <<'CLIEOF'
#!/bin/bash
if [[ "$1" == "-p" && "$2" == "127.0.0.1:15888" && "$3" == "route" ]]; then
  cat <<'ROUTEEOF'
+---------------+-------------+------------------+----------+
| ipv4          | hostname    | proxy_cidrs      | next_hop |
+---------------+-------------+------------------+----------+
| 10.144.144.20 | tr3600-test | 192.168.103.0/24 | DIRECT   |
+---------------+-------------+------------------+----------+
ROUTEEOF
  exit 0
fi
exit 1
CLIEOF
chmod +x "$mock_cli"
CAIRN_EASYTIER_CLI_BIN="$mock_cli"

curl() {
  local out="" url="" has_max_time="0" write_fmt=""
  while [[ $# -gt 0 ]]; do
    case "$1" in
      -o) out="$2"; shift 2 ;;
      -w) write_fmt="$2"; shift 2 ;;
      http://*|https://*) url="$1"; shift ;;
      --connect-timeout) shift 2 ;;
      --max-time) has_max_time="1"; shift 2 ;;
      *) shift ;;
    esac
  done
  [[ "$has_max_time" == "1" ]] || return 99
  case "$url" in
    http://10.144.144.20/api/session)
      [[ -n "$write_fmt" ]] && printf '000'
      return 28
      ;;
    http://192.168.103.1/api/session)
      printf '{"authenticated":false,"brand":{"product_name":"Cairn"}}' > "$out"
      [[ -n "$write_fmt" ]] && printf '200'
      return 0
      ;;
    *)
      [[ -n "$write_fmt" ]] && printf '000'
      return 7
      ;;
  esac
}
ROUTER="http://10.144.144.20"
resolve_reachable_router_url "$ROUTER" "$work" "$work"
[[ "$ROUTER" == "http://192.168.103.1" ]]

# Case 6b-5: Reject non-CairnOS HTTP 200 HTML response (never redirect pairing to non-CairnOS device)
curl() {
  local out="" url="" write_fmt=""
  while [[ $# -gt 0 ]]; do
    case "$1" in
      -o) out="$2"; shift 2 ;;
      -w) write_fmt="$2"; shift 2 ;;
      http://*|https://*) url="$1"; shift ;;
      --connect-timeout|--max-time) shift 2 ;;
      *) shift ;;
    esac
  done
  case "$url" in
    http://192.168.103.1/api/session)
      printf '<html><body>ISP Modem</body></html>' > "$out"
      [[ -n "$write_fmt" ]] && printf '200'
      return 0
      ;;
    *)
      [[ -n "$write_fmt" ]] && printf '000'
      return 28
      ;;
  esac
}
ROUTER="http://10.144.144.20"
resolve_reachable_router_url "$ROUTER" "$work" "$work"
[[ "$ROUTER" == "http://10.144.144.20" ]]

# Case 6b-6: Preserve explicit port and NEVER downgrade https:// to plaintext http://
curl() {
  local out="" url="" write_fmt=""
  while [[ $# -gt 0 ]]; do
    case "$1" in
      -o) out="$2"; shift 2 ;;
      -w) write_fmt="$2"; shift 2 ;;
      http://*|https://*) url="$1"; shift ;;
      --connect-timeout|--max-time) shift 2 ;;
      *) shift ;;
    esac
  done
  case "$url" in
    http://192.168.103.1:8080/api/session|http://192.168.103.1/api/session)
      printf '{"authenticated":false,"brand":{"product_name":"Cairn"}}' > "$out"
      [[ -n "$write_fmt" ]] && printf '200'
      return 0
      ;;
    *)
      [[ -n "$write_fmt" ]] && printf '000'
      return 28
      ;;
  esac
}
# Explicit port preserved
ROUTER="http://10.144.144.20:8080"
resolve_reachable_router_url "$ROUTER" "$work" "$work"
[[ "$ROUTER" == "http://192.168.103.1:8080" ]]
# https:// must NOT downgrade to http://192.168.103.1 even though http:// returns 200
ROUTER="https://10.144.144.20"
resolve_reachable_router_url "$ROUTER" "$work" "$work"
[[ "$ROUTER" == "https://10.144.144.20" ]]

# Case 6b-7: Directory named easytier-cli must not be treated as executable binary
fake_cli_dir="${work}/dir-test"
mkdir -p "${fake_cli_dir}/easytier-cli"
CAIRN_EASYTIER_CLI_BIN="${fake_cli_dir}/easytier-cli"
if find_easytier_cli "$fake_cli_dir" >/dev/null 2>&1; then
  echo "expected directory named easytier-cli not to be returned by find_easytier_cli" >&2
  exit 1
fi
`
	if out, err := exec.Command(bashExe, "-c", resilienceTest).CombinedOutput(); err != nil {
		t.Fatalf("resilience tests failed: %v\n%s", err, string(out))
	}

	// 7. Verify --dry-run displays default COS fallback and respects --mirror off / CAIRN_COMPUTE_MIRROR_URL=none
	if !strings.Contains(dryOut, "备源: https://cairn-test-1251061640.cos.ap-guangzhou.myqcloud.com/apps/cairn-compute-agent-linux-amd64") {
		t.Fatalf("--dry-run output missing default COS fallback mirror:\n%s", dryOut)
	}
	offCmd := exec.Command(bashExe, scriptPath, "--dry-run", "--mirror", "off")
	offCmd.Env = append(os.Environ(), "CAIRN_TEST_OS=linux", "CAIRN_TEST_ARCH=x86_64", "CAIRN_TEST_EUID=1000")
	offOut, err := offCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("--dry-run --mirror off failed: %v\n%s", err, string(offOut))
	}
	if !strings.Contains(string(offOut), "备源: (已禁用)") {
		t.Fatalf("expected fallback disabled in --mirror off output:\n%s", string(offOut))
	}

	// 8. Verify extract_zip_archive fallback paths: apt-get auto-install and python3 -m zipfile fallback
	zipFallbackTest := `
set -euo pipefail
CAIRN_INSTALLER_LIB_ONLY=1 source "` + scriptPath + `"

work_tmp="$(mktemp -d)"
trap 'rm -rf "$work_tmp"' EXIT

# Helper to build a minimal PATH dir without unzip/apt-get/python3
REAL_MKDIR="$(command -v mkdir)"
REAL_CAT="$(command -v cat)"
REAL_CHMOD="$(command -v chmod)"
make_clean_bin() {
  local d="$1"
  mkdir -p "$d"
  printf '#!/bin/bash\nexec "%s" "$@"\n' "$REAL_MKDIR" > "${d}/mkdir"
  printf '#!/bin/bash\nexec "%s" "$@"\n' "$REAL_CAT" > "${d}/cat"
  printf '#!/bin/bash\nexec "%s" "$@"\n' "$REAL_CHMOD" > "${d}/chmod"
  chmod +x "${d}/mkdir" "${d}/cat" "${d}/chmod"
}

touch "${work_tmp}/fake.zip"

# Case 8a: unzip missing, non-root -> falls back to python3 -m zipfile -e
clean_py="${work_tmp}/clean_py"
make_clean_bin "$clean_py"
cat > "${clean_py}/python3" <<'PYEOF'
#!/bin/bash
if [[ "$1" == "-m" && "$2" == "zipfile" && "$3" == "-e" ]]; then
  /usr/bin/mkdir -p "$5/easytier-linux-x86_64" 2>/dev/null || mkdir -p "$5/easytier-linux-x86_64"
  printf '#!/bin/sh\necho FROM-PY-ZIP\n' > "$5/easytier-linux-x86_64/easytier-core"
  exit 0
fi
exit 1
PYEOF
chmod +x "${clean_py}/python3"

(
  export CAIRN_TEST_EUID=1000
  export PATH="$clean_py"
  extract_zip_archive "${work_tmp}/fake.zip" "${work_tmp}/out_py"
)
grep -Fq "FROM-PY-ZIP" "${work_tmp}/out_py/easytier-linux-x86_64/easytier-core"

# Case 8b: unzip missing, root -> tries apt-get install unzip and succeeds
clean_apt="${work_tmp}/clean_apt"
make_clean_bin "$clean_apt"
cat > "${clean_apt}/apt-get" <<APTEOF
#!/bin/bash
if [[ "\$1" == "install" ]]; then
  cat > "${clean_apt}/unzip" <<'UNZEOF'
#!/bin/bash
dest=""
while [[ \$# -gt 0 ]]; do
  if [[ "\$1" == "-d" ]]; then dest="\$2"; shift 2; else shift; fi
done
mkdir -p "\${dest}/easytier-linux-x86_64"
printf '#!/bin/sh\necho FROM-APT-UNZIP\n' > "\${dest}/easytier-linux-x86_64/easytier-core"
UNZEOF
  chmod +x "${clean_apt}/unzip"
fi
exit 0
APTEOF
chmod +x "${clean_apt}/apt-get"

(
  export CAIRN_TEST_EUID=0
  export PATH="$clean_apt"
  extract_zip_archive "${work_tmp}/fake.zip" "${work_tmp}/out_apt"
)
grep -Fq "FROM-APT-UNZIP" "${work_tmp}/out_apt/easytier-linux-x86_64/easytier-core"

# Case 8c: neither unzip, pkg manager, nor python3 -> returns non-zero with clear error
clean_empty="${work_tmp}/clean_empty"
make_clean_bin "$clean_empty"
err_out="$(
  export CAIRN_TEST_EUID=1000
  export PATH="$clean_empty"
  extract_zip_archive "${work_tmp}/fake.zip" "${work_tmp}/out_fail" 2>&1 || true
)"
printf '%s\n' "$err_out" | grep -Fq "系统缺少 unzip 且 python3 不可用"
if (
  export CAIRN_TEST_EUID=1000
  export PATH="$clean_empty"
  extract_zip_archive "${work_tmp}/fake.zip" "${work_tmp}/out_fail2" 2>/dev/null
); then
  echo "expected extract_zip_archive to fail when unzip and python3 are both missing" >&2
  exit 1
fi

# Case 8d: root + apt-get fails -> falls back to python3 -m zipfile -e
clean_apt_fail="${work_tmp}/clean_apt_fail"
make_clean_bin "$clean_apt_fail"
printf '#!/bin/bash\nexit 100\n' > "${clean_apt_fail}/apt-get"
chmod +x "${clean_apt_fail}/apt-get"
cp "${clean_py}/python3" "${clean_apt_fail}/python3"
(
  export CAIRN_TEST_EUID=0
  export PATH="$clean_apt_fail"
  extract_zip_archive "${work_tmp}/fake.zip" "${work_tmp}/out_apt_fallback"
)
grep -Fq "FROM-PY-ZIP" "${work_tmp}/out_apt_fallback/easytier-linux-x86_64/easytier-core"

# Case 8e: corrupt archive / unzip failure propagates non-zero even inside conditional if
clean_bad_unzip="${work_tmp}/clean_bad_unzip"
make_clean_bin "$clean_bad_unzip"
printf '#!/bin/bash\nexit 9\n' > "${clean_bad_unzip}/unzip"
chmod +x "${clean_bad_unzip}/unzip"
if (
  export CAIRN_TEST_EUID=1000
  export PATH="$clean_bad_unzip"
  if extract_zip_archive "${work_tmp}/fake.zip" "${work_tmp}/out_bad"; then
    exit 0
  else
    exit 1
  fi
); then
  echo "expected extract_zip_archive to propagate non-zero exit code on corrupt zip" >&2
  exit 1
fi
`
	if out, err := exec.Command(bashExe, "-c", zipFallbackTest).CombinedOutput(); err != nil {
		t.Fatalf("extract_zip_archive fallback tests failed: %v\n%s", err, string(out))
	}

	// 9. Verify ERR_PAIR_CODE_EXPIRED detection, doctor parsing, port conflict detection, and JSON_REPORT emission
	reportTest := `
set -euo pipefail
CAIRN_INSTALLER_LIB_ONLY=1 source "` + scriptPath + `"

# 9a. Pair-code expiration / invalid output detection + quoted secret redaction
is_pair_code_expired_output "[ERROR] 兑换配对码失败: HTTP 401: pair code expired"
is_pair_code_expired_output "[ERROR] 兑换配对码失败: HTTP 400 Bad Request: invalid pair code"
is_pair_code_expired_output "配对码已过期，请重新生成"
! is_pair_code_expired_output "dial tcp 10.144.144.1:80: i/o timeout"

red_line="$(printf "%s\n" "--mesh-secret 'sec_single' --mesh-secret \"sec_double\" --pair-code='PC-1' --token=\"TK-2\" ET_NETWORK_SECRET=\"sec with space\" cairntransit://v1/secret99" | redact_sensitive_lines)"
for leak in sec_single sec_double PC-1 TK-2 "with space" secret99; do
  if printf '%s' "$red_line" | grep -Fq "$leak"; then
    echo "redact_sensitive_lines leaked: $leak in $red_line" >&2
    exit 1
  fi
done

# 9b. Doctor CLI ready count parsing
doc_zero="$(printf '=== cairn-compute-agent 体检报告 ===\n就绪引擎数 : 0\n路由器连通 : [OK] http://10.144.144.1/api/session (HTTP 200, 12ms)\n')"
[[ "$(parse_doctor_cli_ready_count "$doc_zero")" == "0" ]]
doc_two="$(printf '=== cairn-compute-agent 体检报告 ===\n就绪引擎数 : 2\n')"
[[ "$(parse_doctor_cli_ready_count "$doc_two")" == "2" ]]
[[ "$(parse_doctor_cli_ready_count "no match here")" == "0" ]]

# 9c. Port conflict detection from ss output
ss_clean='LISTEN 0 128 127.0.0.1:15888 0.0.0.0:* users:(("easytier-core",pid=123,fd=7))
LISTEN 0 128 10.126.126.2:18620 0.0.0.0:* users:(("cairn-compute-agent",pid=456,fd=8))'
[[ "$(detect_port_conflicts_from_ss 18620 "$ss_clean")" == "false" ]]
ss_bad='LISTEN 0 128 127.0.0.1:18620 0.0.0.0:* users:(("python3",pid=999,fd=3))'
[[ "$(detect_port_conflicts_from_ss 18620 "$ss_bad")" == "true" ]]

# 9d. run_agent_init_and_verify: success with cli_ready_count=0 separates network_ok/paired from cli_ready_count
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
TMP_DIR="$work"
ROUTER="http://192.168.103.1"
PAIR_CODE="ABCD-1234"
PORT="18620"
NO_SERVICE="1"

mock_agent_ok="${work}/mock-agent-ok"
cat > "$mock_agent_ok" <<'EOF'
#!/bin/bash
if [[ "$1" == "init" ]]; then
  echo "[OK] 初始化完成"
  exit 0
elif [[ "$1" == "doctor" ]]; then
  echo "就绪引擎数 : 0"
  echo "路由器连通 : [OK] http://192.168.103.1/api/session (HTTP 200, 5ms)"
  exit 0
fi
exit 0
EOF
chmod +x "$mock_agent_ok"

ip() { printf '4: tun0    inet 10.126.126.8/24 scope global tun0\n'; }
ss() { printf '%s\n' "$ss_clean"; }
curl() {
  local write_fmt=""
  while [[ $# -gt 0 ]]; do
    case "$1" in
      -w) write_fmt="$2"; shift 2 ;;
      *) shift ;;
    esac
  done
  [[ -n "$write_fmt" ]] && printf '200'
  return 0
}

ok_out="$(run_agent_init_and_verify "$mock_agent_ok" "linux" "0" init --router "$ROUTER" --pair-code "$PAIR_CODE")"
printf 'OK_REPORT=%s\n' "$(printf '%s\n' "$ok_out" | grep '^JSON_REPORT=' | tail -n 1)"

# 9e. run_agent_init_and_verify: expired pair code -> ERR_PAIR_CODE_EXPIRED + JSON_REPORT + non-zero exit
mock_agent_exp="${work}/mock-agent-exp"
cat > "$mock_agent_exp" <<'EOF'
#!/bin/bash
echo "[ERROR] 兑换配对码失败: HTTP 401: pair code expired (--pair-code ABCD-1234)" >&2
exit 1
EOF
chmod +x "$mock_agent_exp"

exp_rc=0
exp_out="$(run_agent_init_and_verify "$mock_agent_exp" "linux" "0" init --router "$ROUTER" --pair-code "$PAIR_CODE" 2>&1)" || exp_rc=$?
[[ "$exp_rc" -ne 0 ]]
printf '%s\n' "$exp_out" | grep -Fq "ERR_PAIR_CODE_EXPIRED"
printf '%s\n' "$exp_out" | grep -Fq "配对码已过期或无效（5 分钟有效），请回路由器刷新配对码后重试"
if printf '%s\n' "$exp_out" | grep -Fq "ABCD-1234"; then
  echo "leaked PAIR_CODE in error output!" >&2
  exit 1
fi
printf 'EXP_REPORT=%s\n' "$(printf '%s\n' "$exp_out" | grep '^JSON_REPORT=' | tail -n 1)"
`
	reportOutBytes, err := exec.Command(bashExe, "-c", reportTest).CombinedOutput()
	if err != nil {
		t.Fatalf("JSON_REPORT & ERR_PAIR_CODE_EXPIRED tests failed: %v\n%s", err, string(reportOutBytes))
	}
	reportOut := string(reportOutBytes)

	parseTaggedJSON := func(prefix string) map[string]any {
		t.Helper()
		for _, line := range strings.Split(reportOut, "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, prefix+"JSON_REPORT=") {
				rawJSON := strings.TrimPrefix(line, prefix+"JSON_REPORT=")
				var m map[string]any
				if err := json.Unmarshal([]byte(rawJSON), &m); err != nil {
					t.Fatalf("invalid JSON for %s: %v\nraw=%s", prefix, err, rawJSON)
				}
				return m
			}
		}
		t.Fatalf("missing %sJSON_REPORT= in output:\n%s", prefix, reportOut)
		return nil
	}

	okJSON := parseTaggedJSON("OK_REPORT=")
	if okJSON["component"] != "compute" || okJSON["network_ok"] != true || okJSON["paired"] != true ||
		okJSON["mesh_ip"] != "10.126.126.8" || okJSON["router_url"] != "http://192.168.103.1" ||
		okJSON["router_http_status"] != float64(200) || okJSON["port_conflicts"] != false ||
		okJSON["cli_ready_count"] != float64(0) ||
		okJSON["cli_note"] != "底座已就绪，按需登录官方 CLI 即可" {
		t.Fatalf("unexpected OK JSON_REPORT: %#v", okJSON)
	}

	expJSON := parseTaggedJSON("EXP_REPORT=")
	if expJSON["component"] != "compute" || expJSON["paired"] != false ||
		expJSON["error_code"] != "ERR_PAIR_CODE_EXPIRED" || expJSON["network_ok"] != true {
		t.Fatalf("unexpected EXP JSON_REPORT: %#v", expJSON)
	}
}

func TestInstallComputeAgentScriptForceRestartServiceOnReinstall(t *testing.T) {
	bashExe := locateBashExecutable()
	if bashExe == "" {
		t.Skip("bash not available on this host")
	}

	scriptPath := toBashPath(installerScriptPath(t))
	restartTest := `
set -euo pipefail
CAIRN_INSTALLER_LIB_ONLY=1 source "` + scriptPath + `"

work_tmp="$(mktemp -d)"
trap 'rm -rf "$work_tmp"' EXIT
log_file="${work_tmp}/calls.log"
fake_bin="${work_tmp}/cairn-compute-agent"

cat > "$fake_bin" <<BINEOF
#!/bin/bash
printf 'bin:%s\n' "\$*" >> "${log_file}"
exit 0
BINEOF
chmod +x "$fake_bin"

systemctl() {
  printf 'systemctl:%s\n' "$*" >> "${log_file}"
  return 0
}

# Case 1: root (uid=0) -> runs install-service then systemctl restart cairn-compute-agent.service
: > "$log_file"
install_and_restart_compute_service "$fake_bin" 0
got_root="$(cat "$log_file")"
want_root="$(printf 'bin:install-service\nsystemctl:restart cairn-compute-agent.service')"
[[ "$got_root" == "$want_root" ]]

# Case 2: non-root (uid=1000) -> runs install-service then systemctl --user restart cairn-compute-agent.service
: > "$log_file"
install_and_restart_compute_service "$fake_bin" 1000
got_user="$(cat "$log_file")"
want_user="$(printf 'bin:install-service\nsystemctl:--user restart cairn-compute-agent.service')"
[[ "$got_user" == "$want_user" ]]

# Case 3: systemctl restart failure propagates non-zero
systemctl() {
  return 7
}
if install_and_restart_compute_service "$fake_bin" 0; then
  echo "expected restart failure to propagate non-zero" >&2
  exit 1
fi
`
	if out, err := exec.Command(bashExe, "-c", restartTest).CombinedOutput(); err != nil {
		t.Fatalf("install_and_restart_compute_service regression test failed: %v\n%s", err, string(out))
	}
}
