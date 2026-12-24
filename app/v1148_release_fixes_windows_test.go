//go:build windows

package main

import (
	"strings"
	"testing"
)

func TestTFTPFirewallHardeningProfileAnyAndProgram(t *testing.T) {
	exePath := `C:\Program Files\CairnHelper\CairnHelper.exe`
	rules := buildTFTPFirewallAddArgs(exePath)
	if len(rules) != 2 {
		t.Fatalf("expected 2 firewall add rules (UDP 69 + program), got %d", len(rules))
	}

	joined0 := strings.Join(rules[0], " ")
	for _, want := range []string{
		"name=" + tftpRecoveryFirewallRuleName,
		"dir=in",
		"action=allow",
		"profile=any",
		"protocol=UDP",
		"localport=69",
	} {
		if !strings.Contains(joined0, want) {
			t.Fatalf("rule 0 missing %q: %s", want, joined0)
		}
	}

	joined1 := strings.Join(rules[1], " ")
	for _, want := range []string{
		"name=" + tftpRecoveryFirewallRuleName,
		"dir=in",
		"action=allow",
		"profile=any",
		"protocol=UDP",
		"program=" + exePath,
	} {
		if !strings.Contains(joined1, want) {
			t.Fatalf("rule 1 missing %q: %s", want, joined1)
		}
	}

	// Empty selfExe still produces UDP 69 rule with profile=any
	rulesEmpty := buildTFTPFirewallAddArgs("")
	if len(rulesEmpty) != 1 {
		t.Fatalf("expected 1 rule when selfExe is empty, got %d", len(rulesEmpty))
	}

	// Delete rule deletes by exact shared name (clears all rules under that name)
	delJoined := strings.Join(buildTFTPFirewallDeleteArgs(), " ")
	if !strings.Contains(delJoined, "delete rule") || !strings.Contains(delJoined, "name="+tftpRecoveryFirewallRuleName) {
		t.Fatalf("unexpected firewall delete args: %s", delJoined)
	}
}

func TestRestoreEthernetDHCPIdempotencyHelper(t *testing.T) {
	cases := []struct {
		out  string
		want bool
	}{
		{"此接口已启用 DHCP。", true},
		{"DHCP 已经在此接口上启用。\r\n", true},
		{"DHCP is already enabled on this interface.", true},
		{"Element not found.", false},
		{"找不到元素。", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := isNetshDHCPAlreadyEnabledOutput(tc.out); got != tc.want {
			t.Errorf("isNetshDHCPAlreadyEnabledOutput(%q) = %v, want %v", tc.out, got, tc.want)
		}
	}
}
