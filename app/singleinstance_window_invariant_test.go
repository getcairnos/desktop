//go:build windows

package main

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestStandaloneAppWindowInvariant is a permanent CI hard gate (ADR-028) guaranteeing that
// CairnHelper's control panel & AI diagnostic drawer ALWAYS launch as a standalone 436x580
// centered desktop app window (--app=...) and NEVER silently regress into a regular browser tab.
func TestStandaloneAppWindowInvariant(t *testing.T) {
	// 1. Static AST audit across all non-test app/*.go files.
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("glob *.go failed: %v", err)
	}
	if len(files) == 0 {
		t.Fatalf("expected app/*.go files in working directory")
	}

	mustUsePanelWindow := map[string]bool{
		"OpenPanel":            false,
		"OpenAIDrawer":         false,
		"wakeExistingInstance": false,
	}

	fset := token.NewFileSet()
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, parseErr := parser.ParseFile(fset, file, nil, 0)
		if parseErr != nil {
			t.Fatalf("parse %s failed: %v", file, parseErr)
		}
		for _, decl := range parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			fnName := fn.Name.Name
			_, isProtectedPanelEntry := mustUsePanelWindow[fnName]

			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				ident, ok := call.Fun.(*ast.Ident)
				if !ok {
					return true
				}
				if isProtectedPanelEntry {
					if ident.Name == "OpenURLInBrowser" {
						pos := fset.Position(call.Pos())
						t.Fatalf("ADR-028 VIOLATION: panel entry %s (%s:%d) must NEVER call OpenURLInBrowser; use OpenPanelWindow instead",
							fnName, pos.Filename, pos.Line)
					}
					if ident.Name == "OpenPanelWindow" {
						mustUsePanelWindow[fnName] = true
					}
				}
				// Outside OpenPanelWindow's extreme no-browser fallback, no caller may pass panelURL
				// or DefaultWebPanelPort into OpenURLInBrowser.
				if ident.Name == "OpenURLInBrowser" && fnName != "OpenPanelWindow" {
					for _, arg := range call.Args {
						ast.Inspect(arg, func(an ast.Node) bool {
							switch x := an.(type) {
							case *ast.Ident:
								if x.Name == "DefaultWebPanelPort" || x.Name == "panelURL" {
									pos := fset.Position(call.Pos())
									t.Fatalf("ADR-028 VIOLATION: %s (%s:%d) passes %s to OpenURLInBrowser",
										fnName, pos.Filename, pos.Line, x.Name)
								}
							case *ast.SelectorExpr:
								if x.Sel != nil && x.Sel.Name == "panelURL" {
									pos := fset.Position(call.Pos())
									t.Fatalf("ADR-028 VIOLATION: %s (%s:%d) passes panelURL to OpenURLInBrowser",
										fnName, pos.Filename, pos.Line)
								}
							}
							return true
						})
					}
				}
				return true
			})
		}
	}

	for fnName, seen := range mustUsePanelWindow {
		if !seen {
			t.Fatalf("ADR-028 VIOLATION: expected %s to invoke OpenPanelWindow", fnName)
		}
	}

	// 2. Verify buildPanelBrowserArgs includes all required standalone app window flags.
	profileDir := filepath.Join(t.TempDir(), "panel-profile")
	args := buildPanelBrowserArgs("http://127.0.0.1:18618/", profileDir)
	joined := strings.Join(args, " ")

	requiredTokens := []string{
		"--app=http://127.0.0.1:18618/",
		"--window-size=436,640",
		"--window-position=",
		"--user-data-dir=" + profileDir,
		"--no-first-run",
		"--no-default-browser-check",
	}
	for _, tok := range requiredTokens {
		if !strings.Contains(joined, tok) {
			t.Fatalf("ADR-028 VIOLATION: buildPanelBrowserArgs missing %q; got %v", tok, args)
		}
	}

	// 3. Verify isPanelWindowTitle strictly matches ONLY the standalone app window
	// and rejects regular browser tabs (Chrome/Edge/Chromium/Brave/Firefox).
	if !isPanelWindowTitle(PanelWindowTitle) {
		t.Fatalf("expected isPanelWindowTitle(%q) == true", PanelWindowTitle)
	}
	if !isPanelWindowTitle(AppNameCN) {
		t.Fatalf("expected isPanelWindowTitle(%q) == true", AppNameCN)
	}
	rejectedTitles := []string{
		"",
		"   ",
		PanelWindowTitle + " - Google Chrome",
		PanelWindowTitle + " - Microsoft Edge",
		PanelWindowTitle + " — Microsoft Edge",
		AppNameCN + " - Google Chrome",
		AppNameCN + " - Microsoft Edge",
		AppNameCN + " — Microsoft Edge",
		AppNameCN + " - Chromium",
		AppNameCN + " - Brave",
		AppNameCN + " - Vivaldi",
		AppNameCN + " - Opera",
		AppNameCN + " - Mozilla Firefox",
		AppNameCN + " — Mozilla Firefox",
		AppNameCN + " - Google Chrome (Incognito)",
		"Other Window",
	}
	for _, title := range rejectedTitles {
		if isPanelWindowTitle(title) {
			t.Fatalf("ADR-028 VIOLATION: isPanelWindowTitle(%q) must be false to prevent focusing regular browser tabs", title)
		}
	}
}

func TestSanitizePanelProfilePlacement(t *testing.T) {
	profileDir := t.TempDir()
	defaultDir := filepath.Join(profileDir, "Default")
	if err := os.MkdirAll(defaultDir, 0o755); err != nil {
		t.Fatalf("mkdir Default failed: %v", err)
	}
	prefPath := filepath.Join(defaultDir, "Preferences")
	initial := `{
		"browser": {
			"app_window_placement": {"127": {"0": {"0": {"1_/": {"left": 1855, "top": 502, "right": 2291, "bottom": 1082, "maximized": true}}}}},
			"window_placement": {"maximized": true, "left": 0, "top": 0, "right": 1920, "bottom": 1080},
			"window_placement_popup": {"left": 10, "top": 10},
			"has_used_default_theme": true
		},
		"profile": {"name": "Cairn"}
	}`
	if err := os.WriteFile(prefPath, []byte(initial), 0o600); err != nil {
		t.Fatalf("write Preferences failed: %v", err)
	}

	sanitizePanelProfilePlacement(profileDir)

	raw, err := os.ReadFile(prefPath)
	if err != nil {
		t.Fatalf("read sanitized Preferences failed: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal sanitized Preferences failed: %v", err)
	}
	browserSection, ok := doc["browser"].(map[string]any)
	if !ok {
		t.Fatalf("expected browser section to remain present")
	}
	for _, removed := range []string{"app_window_placement", "window_placement", "window_placement_popup"} {
		if _, exists := browserSection[removed]; exists {
			t.Fatalf("expected %q to be removed from Preferences", removed)
		}
	}
	if v, ok := browserSection["has_used_default_theme"].(bool); !ok || !v {
		t.Fatalf("expected unrelated browser preference has_used_default_theme to be preserved")
	}
	if prof, ok := doc["profile"].(map[string]any); !ok || prof["name"] != "Cairn" {
		t.Fatalf("expected unrelated top-level profile section to be preserved")
	}
}

func TestComputeTargetPanelPixelBounds(t *testing.T) {
	// 100% DPI (96): 1920x1040 work area -> 436x640 centered at (742, 200)
	x, y, w, h, ok := computeTargetPanelPixelBounds(0, 0, 1920, 1040, 96, PanelWindowWidth, PanelWindowHeight)
	if !ok || w != 436 || h != 640 || x != 742 || y != 200 {
		t.Fatalf("96 DPI bounds mismatch: got (%d,%d %dx%d ok=%v)", x, y, w, h, ok)
	}
	// 150% DPI (144): 2560x1392 work area -> 654x960 centered at (953, 216)
	x2, y2, w2, h2, ok2 := computeTargetPanelPixelBounds(0, 0, 2560, 1392, 144, PanelWindowWidth, PanelWindowHeight)
	if !ok2 || w2 != 654 || h2 != 960 || x2 != 953 || y2 != 216 {
		t.Fatalf("144 DPI bounds mismatch: got (%d,%d %dx%d ok=%v)", x2, y2, w2, h2, ok2)
	}
}

func TestSetupVersionMatchesAppVersion(t *testing.T) {
	setupSrc, err := os.ReadFile(filepath.Join("cmd", "setup", "main.go"))
	if err != nil {
		t.Fatalf("read cmd/setup/main.go failed: %v", err)
	}
	wantQuoted := `"` + AppVersion + `"`
	matched := false
	for _, line := range strings.Split(string(setupSrc), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "setupAppVersion") && strings.Contains(trimmed, wantQuoted) {
			matched = true
			break
		}
	}
	if !matched {
		t.Fatalf("cmd/setup/main.go setupAppVersion out of sync with AppVersion %s", AppVersion)
	}
}
