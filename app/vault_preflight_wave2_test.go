package main

import (
	"context"
	"strings"
	"testing"
)

func TestVaultPreflightFailClosedOnIPv6LeakAndExitIPMismatch(t *testing.T) {
	// 1. ValidateExitProfileReady must fail closed when ExitIP != PinnedExitIP even if DriftDetected=false.
	ok, _, reason := ValidateExitProfileReady(&ExitProfile{
		Online:           true,
		Ready:            true,
		FixedResidential: true,
		DriftDetected:    false,
		IANATimezone:     "America/Los_Angeles",
		ExitIP:           "198.51.100.99",
		PinnedExitIP:     "198.51.100.10",
	}, "linux")
	if ok || !strings.Contains(reason, "不一致") {
		t.Fatalf("expected fail-closed on ExitIP != PinnedExitIP, got ok=%v reason=%q", ok, reason)
	}

	// 2. RunVaultPreflight must fail closed when IPv6DirectLeak is true.
	vm := NewVaultManager(nil)
	vm.platformOverride = "linux"
	vm.fetchExitProfileFn = func(ctx context.Context) ExitProfileFetchResult {
		return ExitProfileFetchResult{
			OK: true,
			Profile: &ExitProfile{
				Online:           true,
				Ready:            true,
				FixedResidential: true,
				CountryCode:      "US",
				IANATimezone:     "America/Los_Angeles",
				ExitIP:           "198.51.100.10",
				PinnedExitIP:     "198.51.100.10",
			},
		}
	}
	vm.findChromeFn = func() string { return "/usr/bin/google-chrome" }
	vm.collectConflictsFn = func() LocalOSConflictSnapshot {
		return LocalOSConflictSnapshot{IPv6DirectLeak: true}
	}

	pf := vm.RunVaultPreflight(context.Background(), nil)
	if pf.OK {
		t.Fatalf("expected RunVaultPreflight to fail closed when IPv6DirectLeak=true, got %+v", pf)
	}
	foundIPv6Fail := false
	for _, c := range pf.Checks {
		if c.Key == "ipv6_leak" && !c.OK {
			foundIPv6Fail = true
			break
		}
	}
	if !foundIPv6Fail {
		t.Fatalf("expected failed ipv6_leak check in preflight result, got %+v", pf.Checks)
	}

	// When IPv6DirectLeak=false, preflight passes cleanly.
	vm.collectConflictsFn = func() LocalOSConflictSnapshot {
		return LocalOSConflictSnapshot{IPv6DirectLeak: false}
	}
	pfOK := vm.RunVaultPreflight(context.Background(), nil)
	if !pfOK.OK {
		t.Fatalf("expected RunVaultPreflight OK when IPv6 clean & exit IP matched, got %+v", pfOK)
	}
}
