package computecore

import (
	"net"
	"strings"
	"testing"
	"time"
)

func TestValidateMultiIPBindRulesValidAndRejectsInvalid(t *testing.T) {
	hostIPs := map[string]bool{
		"198.51.100.10": true,
		"198.51.100.11": true,
		"10.0.1.20":     true,
	}

	// Empty rules are always valid.
	if err := ValidateMultiIPBindRules(nil, hostIPs); err != nil {
		t.Fatalf("expected nil rules to pass, got: %v", err)
	}

	// Valid ruleset.
	valid := []MultiIPBindRule{
		{Name: "slot-a", ListenIP: "100.64.10.2", ListenPort: 18621, SourceIPv4: "198.51.100.10"},
		{Name: "slot-b", ListenIP: "100.64.10.2", ListenPort: 18622, SourceIPv4: "198.51.100.11"},
		{Name: "slot-c", ListenIP: "10.126.126.5", ListenPort: 18621, SourceIPv4: "10.0.1.20"},
	}
	if err := ValidateMultiIPBindRules(valid, hostIPs); err != nil {
		t.Fatalf("expected valid rules to pass, got: %v", err)
	}

	cases := []struct {
		name      string
		rules     []MultiIPBindRule
		wantMatch string
	}{
		{
			name: "wildcard listen_ip 0.0.0.0 rejected",
			rules: []MultiIPBindRule{
				{Name: "bad-wild", ListenIP: "0.0.0.0", ListenPort: 18621, SourceIPv4: "198.51.100.10"},
			},
			wantMatch: "0.0.0.0",
		},
		{
			name: "wildcard listen_ip :: rejected",
			rules: []MultiIPBindRule{
				{Name: "bad-v6-wild", ListenIP: "::", ListenPort: 18621, SourceIPv4: "198.51.100.10"},
			},
			wantMatch: "::",
		},
		{
			name: "public listen_ip rejected",
			rules: []MultiIPBindRule{
				{Name: "bad-pub", ListenIP: "8.8.8.8", ListenPort: 18621, SourceIPv4: "198.51.100.10"},
			},
			wantMatch: "8.8.8.8",
		},
		{
			name: "privileged port below 1024 rejected",
			rules: []MultiIPBindRule{
				{Name: "bad-low-port", ListenIP: "100.64.10.2", ListenPort: 443, SourceIPv4: "198.51.100.10"},
			},
			wantMatch: "1024..65535",
		},
		{
			name: "port above 65535 rejected",
			rules: []MultiIPBindRule{
				{Name: "bad-high-port", ListenIP: "100.64.10.2", ListenPort: 70000, SourceIPv4: "198.51.100.10"},
			},
			wantMatch: "1024..65535",
		},
		{
			name: "duplicate listen_ip:listen_port rejected",
			rules: []MultiIPBindRule{
				{Name: "first", ListenIP: "100.64.10.2", ListenPort: 18621, SourceIPv4: "198.51.100.10"},
				{Name: "second", ListenIP: "100.64.10.2", ListenPort: 18621, SourceIPv4: "198.51.100.11"},
			},
			wantMatch: "重复占用",
		},
		{
			name: "source_ipv4 not present on host rejected",
			rules: []MultiIPBindRule{
				{Name: "missing-src", ListenIP: "100.64.10.2", ListenPort: 18621, SourceIPv4: "198.51.100.99"},
			},
			wantMatch: "未绑定在本机活跃网卡",
		},
		{
			name: "ipv6 source_ipv4 rejected",
			rules: []MultiIPBindRule{
				{Name: "v6-src", ListenIP: "100.64.10.2", ListenPort: 18621, SourceIPv4: "2001:db8::1"},
			},
			wantMatch: "IPv4",
		},
		{
			name: "ipv4-mapped ipv6 source_ipv4 rejected",
			rules: []MultiIPBindRule{
				{Name: "mapped-v6-src", ListenIP: "100.64.10.2", ListenPort: 18621, SourceIPv4: "::ffff:198.51.100.10"},
			},
			wantMatch: "IPv4-mapped",
		},
		{
			name: "0.0.0.0/8 source_ipv4 rejected",
			rules: []MultiIPBindRule{
				{Name: "zero-net-src", ListenIP: "100.64.10.2", ListenPort: 18621, SourceIPv4: "0.1.2.3"},
			},
			wantMatch: "单播出口",
		},
		{
			name: "loopback source_ipv4 rejected",
			rules: []MultiIPBindRule{
				{Name: "lo-src", ListenIP: "100.64.10.2", ListenPort: 18621, SourceIPv4: "127.0.0.1"},
			},
			wantMatch: "单播出口",
		},
		{
			name: "multicast source_ipv4 rejected",
			rules: []MultiIPBindRule{
				{Name: "mcast-src", ListenIP: "100.64.10.2", ListenPort: 18621, SourceIPv4: "224.0.0.1"},
			},
			wantMatch: "单播出口",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateMultiIPBindRules(tc.rules, hostIPs)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantMatch)
			}
			if !strings.Contains(err.Error(), tc.wantMatch) {
				t.Fatalf("expected error containing %q, got: %v", tc.wantMatch, err)
			}
		})
	}
}

func TestNewSourceBoundDialer(t *testing.T) {
	d, err := NewSourceBoundDialer("198.51.100.10", 12*time.Second)
	if err != nil {
		t.Fatalf("NewSourceBoundDialer failed: %v", err)
	}
	tcpAddr, ok := d.LocalAddr.(*net.TCPAddr)
	if !ok || tcpAddr == nil || tcpAddr.IP.String() != "198.51.100.10" {
		t.Fatalf("unexpected LocalAddr: %#v", d.LocalAddr)
	}
	if d.Timeout != 12*time.Second {
		t.Fatalf("unexpected Timeout: %v", d.Timeout)
	}

	for _, bad := range []string{"", "0.0.0.0", "0.1.2.3", "127.0.0.1", "224.0.0.1", "2001:db8::1", "::ffff:198.51.100.10", "not-an-ip"} {
		if _, err := NewSourceBoundDialer(bad, 5*time.Second); err == nil {
			t.Fatalf("expected NewSourceBoundDialer(%q) to fail", bad)
		}
	}
}

func TestHostInterfaceIPv4SetReturnsNonNil(t *testing.T) {
	m := HostInterfaceIPv4Set()
	if m == nil {
		t.Fatal("expected non-nil map from HostInterfaceIPv4Set")
	}
	for ipStr := range m {
		ip := net.ParseIP(ipStr)
		if ip == nil || ip.To4() == nil || ip.IsLoopback() || ip.IsUnspecified() {
			t.Fatalf("unexpected IP in HostInterfaceIPv4Set: %q", ipStr)
		}
	}
}
