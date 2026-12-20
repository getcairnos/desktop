//go:build windows

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestWindowsRoamingTokenFileACLBlocksUsersAndEveryone(t *testing.T) {
	tmpDir := t.TempDir()
	tokenSubDir := filepath.Join(tmpDir, "cairn-svc-sec")
	tokenPath := filepath.Join(tokenSubDir, "roaming_svc_token")

	srv := NewRoamingServiceServer("127.0.0.1:0", tokenPath)
	if err := srv.Start(); err != nil {
		t.Fatalf("srv.Start() failed: %v", err)
	}
	defer srv.Stop()

	// 1. Verify BOTH parent directory and token file have protected DACL (D:P) with zero Users/Everyone/AuthUsers.
	for label, p := range map[string]string{"dir": tokenSubDir, "token": tokenPath} {
		sddl, err := readFileDACLSDDL(p)
		if err != nil {
			t.Fatalf("readFileDACLSDDL(%s) failed: %v", label, err)
		}
		if !strings.HasPrefix(sddl, "D:P") {
			t.Fatalf("%s DACL must be protected (D:P, inheritance disabled), got %q", label, sddl)
		}
		if !strings.Contains(sddl, ";SY)") || !strings.Contains(sddl, ";BA)") {
			t.Fatalf("%s DACL must grant SYSTEM (SY) and Administrators (BA), got %q", label, sddl)
		}
		for _, forbidden := range []string{";BU)", ";WD)", ";AU)", "S-1-1-0", "S-1-5-32-545", "S-1-5-11"} {
			if strings.Contains(sddl, forbidden) {
				t.Fatalf("%s DACL must NOT grant %s, got %q", label, forbidden, sddl)
			}
		}
	}

	// 2. Verify unprotected or Users-readable file is strictly rejected by isTrustedAdminOrSystemFile.
	untrusted := filepath.Join(tmpDir, "untrusted_owner.sid")
	if err := os.WriteFile(untrusted, []byte("S-1-5-21-1-2-3-1001\n"), 0600); err != nil {
		t.Fatalf("write untrusted sid: %v", err)
	}
	if isTrustedAdminOrSystemFile(untrusted) {
		t.Fatalf("expected file with inherited default DACL to be rejected by isTrustedAdminOrSystemFile")
	}

	// 3. Ensure authenticated client running as the trusted owner user can still read and call /svc/status.
	client := NewRoamingServiceClient("http://"+srv.Addr(), tokenPath)
	st, err := client.Status(context.Background())
	if err != nil || !st.Running {
		t.Fatalf("expected client.Status() to succeed with hardened token ACL, got st=%+v err=%v", st, err)
	}
}

func TestWindowsJunctionAllowlistEscapeIsBlocked(t *testing.T) {
	baseDir := t.TempDir()
	evilTarget := filepath.Join(baseDir, "evil_target")
	if err := os.MkdirAll(evilTarget, 0755); err != nil {
		t.Fatalf("mkdir evilTarget: %v", err)
	}
	if err := os.WriteFile(filepath.Join(evilTarget, easyTierBinaryName), minimalValidPEBytes([]byte("evil-pe")), 0755); err != nil {
		t.Fatalf("write evil pe: %v", err)
	}
	_ = os.WriteFile(filepath.Join(evilTarget, easyTierPacketDLLName), []byte("pkt"), 0644)
	_ = os.WriteFile(filepath.Join(evilTarget, easyTierWintunDLLName), []byte("wintun"), 0644)

	junctionDir := filepath.Join(baseDir, "bin_junction")
	cmd := exec.Command("cmd.exe", "/C", "mklink", "/J", junctionDir, evilTarget)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("unable to create NTFS junction in this environment: %v (%s)", err, string(out))
	}

	// 1. canonicalAllowedDirStrict must reject NTFS junction directly.
	if key, ok := canonicalAllowedDirStrict(junctionDir); ok {
		t.Fatalf("expected NTFS junction %q to be rejected by canonicalAllowedDirStrict, got key=%q", junctionDir, key)
	}

	// 2. Even if junctionDir were passed as an allowedBinDir, handleStartTun MUST refuse to launch via it.
	tokenPath := filepath.Join(baseDir, "sec", "token")
	srv := NewRoamingServiceServer("127.0.0.1:0", tokenPath)
	srv.allowedBinDirs = []string{junctionDir}
	srv.startProcessFn = func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error) {
		return nil, newLimitedBuffer(1024), nil
	}
	if err := srv.Start(); err != nil {
		t.Fatalf("srv.Start() failed: %v", err)
	}
	defer srv.Stop()

	client := NewRoamingServiceClient("http://"+srv.Addr(), tokenPath)
	if _, err := client.StartTun(context.Background(), RoamingSvcStartTunReq{
		BinPath:     filepath.Join(junctionDir, easyTierBinaryName),
		NetworkName: "cairn-net",
	}); err == nil {
		t.Fatalf("expected StartTun via NTFS junction allowlist dir to be rejected")
	}
}

func TestCleanupOrphanedWFPRules_HandlesInUseByDeletingOnlyCairnFilters(t *testing.T) {
	otherSubLayer := wfpGUID{Data1: 0x11223344, Data2: 0x5566, Data3: 0x7788}

	// 1. SubLayer delete initially hits FWP_E_IN_USE -> enumerates, deletes ONLY Cairn filters, retries and succeeds.
	deleteSubLayerCalls := 0
	var deletedFilterIDs []uint64
	err := cleanupOrphanedWFPRulesWithOps(wfpCleanupOps{
		deleteSubLayer: func() uint32 {
			deleteSubLayerCalls++
			if deleteSubLayerCalls == 1 {
				return fwpErrInUse
			}
			return 0
		},
		enumFilters: func() ([]wfpOrphanFilterEntry, error) {
			return []wfpOrphanFilterEntry{
				{FilterID: 101, SubLayerKey: cairnWFPSubLayerGUID},
				{FilterID: 999, SubLayerKey: otherSubLayer},
				{FilterID: 102, SubLayerKey: cairnWFPSubLayerGUID},
			}, nil
		},
		deleteFilter: func(filterID uint64) uint32 {
			deletedFilterIDs = append(deletedFilterIDs, filterID)
			return 0
		},
	})
	if err != nil {
		t.Fatalf("expected FWP_E_IN_USE orphan cleanup to succeed, got %v", err)
	}
	if deleteSubLayerCalls != 2 {
		t.Fatalf("expected 2 deleteSubLayer attempts, got %d", deleteSubLayerCalls)
	}
	if len(deletedFilterIDs) != 2 || deletedFilterIDs[0] != 101 || deletedFilterIDs[1] != 102 {
		t.Fatalf("must delete ONLY Cairn SubLayer filters [101 102], got %v", deletedFilterIDs)
	}

	// 2. SubLayer not found -> idempotent nil without enumeration.
	enumCalled := false
	err2 := cleanupOrphanedWFPRulesWithOps(wfpCleanupOps{
		deleteSubLayer: func() uint32 { return fwpErrSubLayerNotFound },
		enumFilters: func() ([]wfpOrphanFilterEntry, error) {
			enumCalled = true
			return nil, nil
		},
		deleteFilter: func(filterID uint64) uint32 { return 0 },
	})
	if err2 != nil || enumCalled {
		t.Fatalf("expected idempotent nil without enum on FWP_E_SUBLAYER_NOT_FOUND, got err=%v enum=%v", err2, enumCalled)
	}

	// 3. Persistent FWP_E_IN_USE even after deleting filters -> surfaces explicit error.
	err3 := cleanupOrphanedWFPRulesWithOps(wfpCleanupOps{
		deleteSubLayer: func() uint32 { return fwpErrInUse },
		enumFilters: func() ([]wfpOrphanFilterEntry, error) {
			return []wfpOrphanFilterEntry{{FilterID: 201, SubLayerKey: cairnWFPSubLayerGUID}}, nil
		},
		deleteFilter: func(filterID uint64) uint32 { return 0 },
	})
	if err3 == nil || !strings.Contains(err3.Error(), "0x8032000a") {
		t.Fatalf("expected explicit error when SubLayer remains in use after retry, got %v", err3)
	}
}
