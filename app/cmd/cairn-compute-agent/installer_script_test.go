package main

import (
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

# EasyTier unit rendering (KCP + Zstd + EnvironmentFile + peers)
unit="$(render_easytier_service /usr/local/bin/easytier-core /etc/cairn-compute-agent/easytier.env 1 tcp://1.2.3.4:11010 udp://5.6.7.8:11010)"
printf '%s\n' "$unit" | grep -Fq -- '--enable-kcp-proxy --compression zstd'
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
		"--enable-kcp-proxy --compression zstd",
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
}
