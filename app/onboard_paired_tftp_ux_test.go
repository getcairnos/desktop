package main

import (
	"strings"
	"testing"
)

func TestPairedOnboardQuickStartManualOpenAndTFTPProtection(t *testing.T) {
	// 1. HTML: collapse button inside #onboardQuickStartCard header, hidden by default.
	for _, needle := range []string{
		`id="onboardQuickStartCard"`,
		`id="btnOnboardQuickStartCollapse"`,
		`class="btn btn-xs hidden" id="btnOnboardQuickStartCollapse"`,
	} {
		if !strings.Contains(panelBodyHTML, needle) {
			t.Fatalf("panelBodyHTML missing %q", needle)
		}
	}

	// 2. JS: explicit manual-open flag, active guards, collapse handler, and paired poll support.
	for _, needle := range []string{
		`onboardManualOpen: false`,
		`function isTFTPRecoveryActive()`,
		`function isOnboardWizardActive()`,
		`function shouldKeepOnboardQuickStartOpen()`,
		`if (state.onboardManualOpen) return true;`,
		`if (det && det.open) return true;`,
		`if (isTFTPRecoveryActive()) return true;`,
		`if (isOnboardWizardActive()) return true;`,
		`var keepOpen = shouldKeepOnboardQuickStartOpen();`,
		`card.classList.toggle('hidden', !keepOpen);`,
		`if (state.paired && !shouldKeepOnboardQuickStartOpen()) return;`,
		`function openOnboardQuickStartPanel(opts)`,
		`state.onboardManualOpen = true;`,
		`if ($('btnOnboardQuickStartCollapse'))`,
		`if (isTFTPRecoveryActive() || isOnboardWizardActive())`,
		`state.onboardManualOpen = false;`,
		`var tftpSnap = null;`,
		`tftpSnap = data;`,
	} {
		if !strings.Contains(panelScriptHTML, needle) {
			t.Fatalf("panelScriptHTML missing %q", needle)
		}
	}

	// 3. Anti-regression: updateOnboardQuickStartVisibility must NOT unconditionally hide card on state.paired.
	fnStart := strings.Index(panelScriptHTML, `function updateOnboardQuickStartVisibility()`)
	if fnStart < 0 {
		t.Fatalf("updateOnboardQuickStartVisibility not found")
	}
	fnBody := panelScriptHTML[fnStart : fnStart+1200]
	if strings.Contains(fnBody, `if (card) card.classList.add('hidden');`) {
		t.Fatalf("regression: updateOnboardQuickStartVisibility still unconditionally hides onboardQuickStartCard when paired")
	}
}

func TestPairedSettingsMaintenanceFlashAndTFTPEntriesSingleSourceOfTruth(t *testing.T) {
	// 1. Settings routerManageCard has lightweight jump buttons for both new-router flashing and TFTP recovery.
	rmStart := strings.Index(panelBodyHTML, `id="routerManageCard"`)
	if rmStart < 0 {
		t.Fatalf("routerManageCard not found in panelBodyHTML")
	}
	rmEnd := strings.Index(panelBodyHTML[rmStart:], `</section>`)
	if rmEnd < 0 {
		t.Fatalf("routerManageCard closing </section> not found")
	}
	rmHTML := panelBodyHTML[rmStart : rmStart+rmEnd]
	for _, needle := range []string{
		`id="routerManageMaintRow"`,
		`id="btnSettingsOpenOnboardQuickStart"`,
		`id="btnSettingsOpenTFTPRecovery"`,
		`新路由一键刷机`,
		`刷回原厂 / TFTP 救砖`,
	} {
		if !strings.Contains(rmHTML, needle) {
			t.Fatalf("routerManageCard missing %q", needle)
		}
	}

	// 2. Single Source of Truth: TFTP form & start button must exist exactly once in the entire DOM.
	if cnt := strings.Count(panelBodyHTML, `id="onboardTFTPRecoveryDetails"`); cnt != 1 {
		t.Fatalf("expected exactly 1 onboardTFTPRecoveryDetails in DOM, got %d", cnt)
	}
	if cnt := strings.Count(panelBodyHTML, `id="btnTFTPStart"`); cnt != 1 {
		t.Fatalf("expected exactly 1 btnTFTPStart in DOM, got %d", cnt)
	}

	// 3. All 4 entry buttons (2 beginner wizard + 2 paired Settings) reuse openOnboardQuickStartPanel.
	for _, needle := range []string{
		`if ($('btnWizOpenOnboardQuickStart'))`,
		`if ($('btnWizOpenTFTPRecovery'))`,
		`if ($('btnSettingsOpenOnboardQuickStart'))`,
		`if ($('btnSettingsOpenTFTPRecovery'))`,
		`openOnboardQuickStartPanel({ expandTFTP: false, dismissBeginnerWizard: false });`,
		`openOnboardQuickStartPanel({ expandTFTP: true, dismissBeginnerWizard: false });`,
	} {
		if !strings.Contains(panelScriptHTML, needle) {
			t.Fatalf("panelScriptHTML missing %q", needle)
		}
	}

	// 4. CSS: maintenance row wraps cleanly in compact 436px window.
	if !strings.Contains(panelHeadCSS, `.router-manage-maint-row`) {
		t.Fatalf("panelHeadCSS missing .router-manage-maint-row responsive wrap rule")
	}
}
