package main

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// HostActiveApp represents a logical desktop application merged from its main executable,
// child processes, and sibling helpers in the same installation directory.
type HostActiveApp struct {
	AppID        string   `json:"app_id"`
	DisplayName  string   `json:"display_name"`
	MainExe      string   `json:"main_exe"`
	Processes    []string `json:"processes"`
	ProcessCount int      `json:"process_count"`
	ConnCount    int      `json:"conn_count"`
}

// HostProcessSnapshot combines attributed outbound sockets with grouped active desktop applications.
type HostProcessSnapshot struct {
	Sockets    []HostSocketEntry
	ActiveApps []HostActiveApp
}

// EnrichedProcessInfo extends RunningProcessInfo with full executable path and friendly display name.
type EnrichedProcessInfo struct {
	PID         uint32
	ParentPID   uint32
	ExeName     string
	ExePath     string
	DisplayName string
}

// systemNoiseProcessNames lists Windows OS core/background components that should never
// clutter the router's per-app routing UI or consume process-rule slots.
var systemNoiseProcessNames = map[string]bool{
	"system":                      true,
	"system idle process":         true,
	"idle":                        true,
	"registry":                    true,
	"memory compression":          true,
	"secure system":               true,
	"vmmem":                       true,
	"vmmemwsl":                    true,
	"smss.exe":                    true,
	"csrss.exe":                   true,
	"wininit.exe":                 true,
	"winlogon.exe":                true,
	"services.exe":                true,
	"lsass.exe":                   true,
	"lsaiso.exe":                  true,
	"svchost.exe":                 true,
	"dwm.exe":                     true,
	"fontdrvhost.exe":             true,
	"conhost.exe":                 true,
	"sihost.exe":                  true,
	"taskhostw.exe":               true,
	"ctfmon.exe":                  true,
	"spoolsv.exe":                 true,
	"dllhost.exe":                 true,
	"wmiprvse.exe":                true,
	"runtimebroker.exe":           true,
	"searchhost.exe":              true,
	"searchindexer.exe":           true,
	"searchapp.exe":               true,
	"searchprotocolhost.exe":      true,
	"searchfilterhost.exe":        true,
	"msmpeng.exe":                 true,
	"nissrv.exe":                  true,
	"mpcmdrun.exe":                    true,
	"mpdefendercoreservice.exe":       true,
	"securityhealthservice.exe":       true,
	"securityhealthsystray.exe":       true,
	"audiodg.exe":                     true,
	"dashost.exe":                     true,
	"sgrmbroker.exe":                  true,
	"msdtc.exe":                       true,
	"wlanext.exe":                     true,
	"unsecapp.exe":                    true,
	"wmiadap.exe":                     true,
	"vds.exe":                         true,
	"vssvc.exe":                       true,
	"wbengine.exe":                    true,
	"sedsvc.exe":                      true,
	"waasmedicagent.exe":              true,
	"uhssvc.exe":                      true,
	"upfc.exe":                        true,
	"musnotifyicon.exe":               true,
	"wslservice.exe":                  true,
	"vmcompute.exe":                   true,
	"vmms.exe":                        true,
	"vmwp.exe":                        true,
	"taskhost.exe":                    true,
	"rundll32.exe":                    true,
	"logonui.exe":                     true,
	"credentialuibroker.exe":          true,
	"dataexchangehost.exe":            true,
	"pickerhost.exe":                  true,
	"shellhost.exe":                   true,
	"prevhost.exe":                    true,
	"sdiagnhost.exe":                  true,
	"openconsole.exe":                 true,
	"printfilterpipelinesvc.exe":      true,
	"printisolationhost.exe":          true,
	"rdpclip.exe":                     true,
	"tabtip.exe":                      true,
	"sppextcomobj.exe":                true,
	"slui.exe":                        true,
	"dismhost.exe":                    true,
	"chxsmartscreen.exe":              true,
	"windowspackagemanagerserver.exe": true,
	"explorer.exe":                    true,
	"startmenuexperiencehost.exe": true,
	"shellexperiencehost.exe":     true,
	"textinputhost.exe":           true,
	"lockapp.exe":                 true,
	"applicationframehost.exe":    true,
	"backgroundtaskhost.exe":      true,
	"smartscreen.exe":             true,
	"wudfhost.exe":                true,
	"trustedinstaller.exe":        true,
	"tiworker.exe":                true,
	"wuauclt.exe":                 true,
	"usoclient.exe":               true,
	"mousocoreworker.exe":         true,
	"compattelrunner.exe":         true,
	"werfault.exe":                true,
	"wermgr.exe":                  true,
	"taskmgr.exe":                 true,
	"aggregatorhost.exe":          true,
	"widgetservice.exe":           true,
	"widgets.exe":                 true,
	"phoneexperiencehost.exe":     true,
	"crossdeviceresume.exe":       true,
	"gamebar.exe":                 true,
	"gamebarpresencewriter.exe":   true,
	"systemsettings.exe":          true,
	"systemsettingsbroker.exe":    true,
	"useroobebroker.exe":          true,
	"consent.exe":                 true,
	"sppsvc.exe":                  true,
	"msiexec.exe":                 true,
	"cmd.exe":                     true,
	"powershell.exe":              true,
	"cairnhelper.exe":             true,
}

// shellIntermediaryNames are Windows console/shell wrappers that user apps (like IDEs)
// frequently spawn to run child tools (e.g. Cursor.exe -> cmd.exe -> node.exe).
// Walking through them preserves attribution to the enclosing user application.
var shellIntermediaryNames = map[string]bool{
	"cmd.exe":         true,
	"powershell.exe":  true,
	"conhost.exe":     true,
	"openconsole.exe": true,
	"wsl.exe":         true,
}

// systemRootBoundaryNames are OS session/service managers that launch independent user apps.
// Parent-chain walking MUST stop at these boundaries so unrelated apps launched from Explorer
// (e.g. Chrome and Cursor) are never merged together.
var systemRootBoundaryNames = map[string]bool{
	"explorer.exe":                true,
	"services.exe":                true,
	"svchost.exe":                 true,
	"wininit.exe":                 true,
	"winlogon.exe":                true,
	"smss.exe":                    true,
	"lsass.exe":                   true,
	"system":                      true,
	"taskhostw.exe":               true,
	"sihost.exe":                  true,
	"runtimebroker.exe":           true,
	"startmenuexperiencehost.exe": true,
	"searchhost.exe":              true,
	"csrss.exe":                   true,
	"dwm.exe":                     true,
	"dllhost.exe":                 true,
	"wmiprvse.exe":                true,
	"applicationframehost.exe":    true,
	"userinit.exe":                true,
}

// helperExeNames are common auxiliary/child executables that should not outrank
// the main GUI executable when selecting main_exe for an application group.
var helperExeNames = map[string]bool{
	"node.exe":              true,
	"rg.exe":                true,
	"git.exe":               true,
	"bash.exe":              true,
	"sh.exe":                true,
	"python.exe":            true,
	"pythonw.exe":           true,
	"python3.exe":           true,
	"esbuild.exe":           true,
	"helper.exe":            true,
	"update.exe":            true,
	"updater.exe":           true,
	"crashpad_handler.exe":  true,
	"elevation_service.exe": true,
	"chrmstp.exe":           true,
	"nacl64.exe":            true,
	"renderer.exe":          true,
	"worker.exe":            true,
	"gpu.exe":               true,
	"squirrel.exe":          true,
	"uninstall.exe":         true,
}

func defaultSystemRoot() string {
	sr := strings.TrimSpace(os.Getenv("SystemRoot"))
	if sr == "" {
		sr = `C:\Windows`
	}
	return normalizeWinPath(sr)
}

func normalizeWinPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	p = strings.ReplaceAll(p, "/", `\`)
	// Strip \\?\ extended-length prefix if present
	p = strings.TrimPrefix(p, `\\?\`)
	p = strings.TrimRight(p, `\`)
	return strings.ToLower(p)
}

// IsSystemNoiseProcessName reports whether a process name alone identifies a Windows system noise process.
func IsSystemNoiseProcessName(exeName string) bool {
	low := strings.ToLower(strings.TrimSpace(exeName))
	if low == "" {
		return true
	}
	return systemNoiseProcessNames[low]
}

// IsSystemNoiseProcess reports whether a process should be filtered out as Windows OS noise,
// checking both known system process names and paths under %SystemRoot% or Windows Defender.
func IsSystemNoiseProcess(exeName, exePath, systemRoot string) bool {
	if IsSystemNoiseProcessName(exeName) {
		return true
	}
	normPath := normalizeWinPath(exePath)
	if normPath == "" {
		return false
	}
	sr := normalizeWinPath(systemRoot)
	if sr == "" {
		sr = `c:\windows`
	}
	if normPath == sr || strings.HasPrefix(normPath, sr+`\`) {
		return true
	}
	if strings.Contains(normPath, `\windows defender\`) ||
		strings.Contains(normPath, `\windows\system32\`) ||
		strings.Contains(normPath, `\windows\syswow64\`) ||
		strings.Contains(normPath, `\windows\systemapps\`) ||
		strings.Contains(normPath, `\windows\winsxs\`) {
		return true
	}
	return false
}

func isShellIntermediary(exeName string) bool {
	return shellIntermediaryNames[strings.ToLower(strings.TrimSpace(exeName))]
}

func isSystemRootBoundary(exeName string) bool {
	return systemRootBoundaryNames[strings.ToLower(strings.TrimSpace(exeName))]
}

func isHelperExecutableName(exeName string) bool {
	low := strings.ToLower(strings.TrimSpace(exeName))
	if helperExeNames[low] {
		return true
	}
	base := strings.TrimSuffix(low, ".exe")
	for _, suf := range []string{"helper", "updater", "update", "crashpad", "handler", "service", "daemon", "worker", "broker", "launcher", "agent"} {
		if strings.HasSuffix(base, suf) && len(base) > len(suf) {
			return true
		}
	}
	return false
}

func fallbackDisplayNameFromExe(exeName string) string {
	name := strings.TrimSpace(exeName)
	if name == "" {
		return ""
	}
	ext := filepath.Ext(name)
	if strings.EqualFold(ext, ".exe") {
		name = name[:len(name)-len(ext)]
	}
	return strings.TrimSpace(name)
}

func normalizeAppID(mainExe string) string {
	base := strings.ToLower(fallbackDisplayNameFromExe(mainExe))
	if base == "" {
		base = strings.ToLower(strings.TrimSpace(mainExe))
	}
	var b strings.Builder
	b.Grow(len(base))
	for _, r := range base {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else if r == ' ' {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-_.")
	if out == "" {
		return strings.ToLower(strings.TrimSpace(mainExe))
	}
	return out
}

// resolveAppInstallRoot derives a normalized lowercase application installation root
// from a Windows executable path, returning "" for shared/generic directories where
// unrelated executables commonly coexist (e.g. Desktop, Downloads, Temp, System32).
func resolveAppInstallRoot(exePath string) string {
	norm := normalizeWinPath(exePath)
	if norm == "" {
		return ""
	}
	idx := strings.LastIndex(norm, `\`)
	if idx <= 2 { // e.g. "c:\foo.exe"
		return ""
	}
	dir := norm[:idx]
	parts := strings.Split(dir, `\`)
	if len(parts) < 2 {
		return ""
	}

	// Reject generic user/temp directories directly holding standalone exes
	last := parts[len(parts)-1]
	switch last {
	case "desktop", "downloads", "documents", "temp", "tmp", "bin", "scripts", "tools":
		if len(parts) <= 4 && (parts[1] == "users" || len(parts) <= 2) {
			return ""
		}
	}

	// Pattern 1: C:\Users\<user>\AppData\Local\Programs\<App>\...
	for i := 0; i+4 < len(parts); i++ {
		if parts[i] == "appdata" && parts[i+1] == "local" && parts[i+2] == "programs" {
			return strings.Join(parts[:i+4], `\`)
		}
	}

	// Pattern 2: C:\Program Files\<Vendor>\<App>\... or C:\Program Files\<App>\...
	if len(parts) >= 3 && (parts[1] == "program files" || parts[1] == "program files (x86)") {
		vendor := parts[2]
		multiProductVendors := map[string]bool{
			"microsoft":    true,
			"google":       true,
			"adobe":        true,
			"jetbrains":    true,
			"tencent":      true,
			"netease":      true,
			"common files": true,
			"windowsapps":  true,
			"bytedance":    true,
			"alibaba":      true,
		}
		if multiProductVendors[vendor] {
			if len(parts) >= 4 {
				return strings.Join(parts[:4], `\`)
			}
			return ""
		}
		return strings.Join(parts[:3], `\`)
	}

	// Pattern 3: C:\Users\<user>\AppData\Local\<App>\... or Roaming\<App>\...
	for i := 0; i+2 < len(parts); i++ {
		if parts[i] == "appdata" && (parts[i+1] == "local" || parts[i+1] == "roaming") {
			if i+2 >= len(parts) {
				return ""
			}
			sub := parts[i+2]
			genericAppData := map[string]bool{
				"temp":      true,
				"programs":  true,
				"microsoft": true,
				"google":    true,
				"packages":  true,
				"npm":       true,
			}
			if genericAppData[sub] {
				if i+3 < len(parts) && sub != "temp" && sub != "npm" {
					return strings.Join(parts[:i+4], `\`)
				}
				return ""
			}
			return strings.Join(parts[:i+3], `\`)
		}
	}

	// Pattern 4: Custom directory (e.g. D:\Apps\MyIDE\MyIDE.exe or D:\Tools\Cursor\bin\rg.exe)
	// Avoid merging unrelated binaries directly inside C:\Users\<user>\*
	if len(parts) >= 3 && parts[1] == "users" && len(parts) <= 4 {
		return ""
	}
	return dir
}

func isGenericSharedDir(dir string) bool {
	if dir == "" {
		return true
	}
	parts := strings.Split(dir, `\`)
	if len(parts) <= 1 {
		return true
	}
	if len(parts) == 2 && (parts[1] == "program files" || parts[1] == "program files (x86)" || parts[1] == "users" || parts[1] == "windows" || parts[1] == "programdata") {
		return true
	}
	last := parts[len(parts)-1]
	switch last {
	case "desktop", "downloads", "documents", "temp", "tmp", "appdata", "local", "roaming", "programs":
		return true
	}
	return false
}

func dirOfNormPath(normPath string) string {
	idx := strings.LastIndex(normPath, `\`)
	if idx <= 2 {
		return ""
	}
	return normPath[:idx]
}

// GroupActiveAppsAndAttributeSockets filters out Windows system noise processes,
// merges related main/child/same-install-dir processes into HostActiveApp groups,
// and rewrites child process socket entries' ProcessName to their parent app's MainExe.
func GroupActiveAppsAndAttributeSockets(
	procs []EnrichedProcessInfo,
	rawSockets []HostSocketEntry,
	selfPID uint32,
	systemRoot string,
) ([]HostSocketEntry, []HostActiveApp) {
	if systemRoot == "" {
		systemRoot = defaultSystemRoot()
	}

	byPID := make(map[uint32]EnrichedProcessInfo, len(procs))
	filteredPID := make(map[uint32]bool, len(procs))
	userPIDs := make([]uint32, 0, len(procs))

	for _, p := range procs {
		if p.PID == 0 {
			continue
		}
		p.ExeName = strings.TrimSpace(p.ExeName)
		byPID[p.PID] = p
		if p.PID == selfPID || IsSystemNoiseProcess(p.ExeName, p.ExePath, systemRoot) {
			filteredPID[p.PID] = true
			continue
		}
		userPIDs = append(userPIDs, p.PID)
	}

	// Step 1: Walk ParentPID chain to find highest non-system ancestor for each user PID.
	// Walk through shell intermediaries (cmd.exe, powershell.exe, conhost.exe) so IDE-spawned
	// terminal tools remain attributed to the IDE, while stopping at OS boundaries (explorer.exe, services.exe).
	rootPIDOf := make(map[uint32]uint32, len(userPIDs))
	for _, pid := range userPIDs {
		cur := pid
		bestUserAncestor := pid
		visited := map[uint32]bool{pid: true}
		for depth := 0; depth < 32; depth++ {
			info, ok := byPID[cur]
			if !ok || info.ParentPID == 0 || info.ParentPID == cur || visited[info.ParentPID] {
				break
			}
			parent, exists := byPID[info.ParentPID]
			if !exists {
				break
			}
			visited[parent.PID] = true
			if parent.PID == selfPID || isSystemRootBoundary(parent.ExeName) {
				break
			}
			if !filteredPID[parent.PID] {
				bestUserAncestor = parent.PID
				cur = parent.PID
				continue
			}
			if isShellIntermediary(parent.ExeName) {
				cur = parent.PID
				continue
			}
			// Any other filtered system process stops the chain
			break
		}
		rootPIDOf[pid] = bestUserAncestor
	}

	// Step 2: Union-Find (DSU) over userPIDs to merge by:
	//   a) Parent-child tree root
	//   b) Same normalized application install root
	//   c) Same executable full path or same lowercase exe name (when both paths unknown/matching)
	//   d) Subdirectory containment (e.g. D:\MyIDE\MyIDE.exe and D:\MyIDE\resources\bin\rg.exe)
	n := len(userPIDs)
	parentIdx := make([]int, n)
	pidToIdx := make(map[uint32]int, n)
	for i, pid := range userPIDs {
		parentIdx[i] = i
		pidToIdx[pid] = i
	}
	var find func(int) int
	find = func(x int) int {
		for parentIdx[x] != x {
			parentIdx[x] = parentIdx[parentIdx[x]]
			x = parentIdx[x]
		}
		return x
	}
	union := func(a, b int) {
		ra, rb := find(a), find(b)
		if ra != rb {
			parentIdx[rb] = ra
		}
	}

	// 2a. Merge by process tree root
	for i, pid := range userPIDs {
		rp := rootPIDOf[pid]
		if ri, ok := pidToIdx[rp]; ok {
			union(ri, i)
		}
	}

	// 2b. Merge by install root & exe name
	installRootOwner := make(map[string]int, n)
	exeNameOwner := make(map[string]int, n)
	dirOwner := make(map[string]int, n)
	nonGenericDirs := make([]string, 0, n)

	for i, pid := range userPIDs {
		p := byPID[pid]
		if root := resolveAppInstallRoot(p.ExePath); root != "" {
			if prev, ok := installRootOwner[root]; ok {
				union(prev, i)
			} else {
				installRootOwner[root] = i
			}
		}
		if lowExe := strings.ToLower(p.ExeName); lowExe != "" && !isHelperExecutableName(p.ExeName) {
			if prev, ok := exeNameOwner[lowExe]; ok {
				union(prev, i)
			} else {
				exeNameOwner[lowExe] = i
			}
		}
		if dir := dirOfNormPath(normalizeWinPath(p.ExePath)); dir != "" && !isGenericSharedDir(dir) {
			if prev, ok := dirOwner[dir]; ok {
				union(prev, i)
			} else {
				dirOwner[dir] = i
				nonGenericDirs = append(nonGenericDirs, dir)
			}
		}
	}

	// 2c. Merge subdirectory containment (e.g. D:\Cursor\Cursor.exe + D:\Cursor\resources\app\rg.exe)
	sort.Slice(nonGenericDirs, func(i, j int) bool {
		return len(nonGenericDirs[i]) < len(nonGenericDirs[j])
	})
	for i := 0; i < len(nonGenericDirs); i++ {
		prefix := nonGenericDirs[i] + `\`
		ownerI := dirOwner[nonGenericDirs[i]]
		for j := i + 1; j < len(nonGenericDirs); j++ {
			if strings.HasPrefix(nonGenericDirs[j], prefix) {
				union(ownerI, dirOwner[nonGenericDirs[j]])
			}
		}
	}

	// Step 3: Collect groups and choose canonical main_exe & display_name for each group
	type groupBucket struct {
		members []EnrichedProcessInfo
		rootPID map[uint32]bool
	}
	buckets := make(map[int]*groupBucket)
	for i, pid := range userPIDs {
		r := find(i)
		b, ok := buckets[r]
		if !ok {
			b = &groupBucket{rootPID: map[uint32]bool{}}
			buckets[r] = b
		}
		b.members = append(b.members, byPID[pid])
		b.rootPID[rootPIDOf[pid]] = true
	}

	// Count raw sockets per PID to help tie-break main process if needed
	sockCountByPID := make(map[uint32]int, len(rawSockets))
	for _, s := range rawSockets {
		if s.PID > 0 {
			sockCountByPID[s.PID]++
		}
	}

	pidToMainExe := make(map[uint32]string, len(userPIDs))
	appByMainLow := make(map[string]*HostActiveApp, len(buckets))

	for _, b := range buckets {
		mainProc := pickMainProcess(b.members, b.rootPID, sockCountByPID)
		mainExe := mainProc.ExeName
		mainLow := strings.ToLower(mainExe)

		app, exists := appByMainLow[mainLow]
		if !exists {
			disp := strings.TrimSpace(mainProc.DisplayName)
			if disp == "" {
				disp = fallbackDisplayNameFromExe(mainExe)
			}
			app = &HostActiveApp{
				AppID:       normalizeAppID(mainExe),
				DisplayName: disp,
				MainExe:     mainExe,
				Processes:   []string{mainExe},
			}
			appByMainLow[mainLow] = app
		}

		procSet := make(map[string]bool, len(app.Processes)+len(b.members))
		for _, pn := range app.Processes {
			procSet[strings.ToLower(pn)] = true
		}
		for _, m := range b.members {
			pidToMainExe[m.PID] = app.MainExe
			app.ProcessCount++
			lowM := strings.ToLower(m.ExeName)
			if lowM != "" && !procSet[lowM] {
				procSet[lowM] = true
				app.Processes = append(app.Processes, m.ExeName)
			}
		}
	}

	// Step 4: Filter and attribute outbound sockets to their group's MainExe
	attributedSockets := make([]HostSocketEntry, 0, len(rawSockets))
	for _, s := range rawSockets {
		if s.PID == selfPID {
			continue
		}
		if s.PID > 0 && filteredPID[s.PID] {
			continue
		}
		if mainExe, ok := pidToMainExe[s.PID]; ok && mainExe != "" {
			orig := strings.TrimSpace(s.ProcessName)
			s.ProcessName = mainExe
			if orig != "" && !strings.EqualFold(orig, mainExe) {
				s.RawProcess = orig
			}
			attributedSockets = append(attributedSockets, s)
			if app, exists := appByMainLow[strings.ToLower(mainExe)]; exists {
				app.ConnCount++
			}
			continue
		}
		// Fallback for race condition where socket PID exited between TCP table & process snapshot
		if IsSystemNoiseProcess(s.ProcessName, "", systemRoot) {
			continue
		}
		name := strings.TrimSpace(s.ProcessName)
		if name == "" {
			continue
		}
		attributedSockets = append(attributedSockets, s)
		low := strings.ToLower(name)
		app, exists := appByMainLow[low]
		if !exists {
			app = &HostActiveApp{
				AppID:        normalizeAppID(name),
				DisplayName:  fallbackDisplayNameFromExe(name),
				MainExe:      name,
				Processes:    []string{name},
				ProcessCount: 1,
			}
			appByMainLow[low] = app
		}
		app.ConnCount++
	}

	// Step 5: Sort processes within each group (main_exe first, rest alphabetical)
	// and sort groups by ConnCount desc, ProcessCount desc, DisplayName asc.
	activeApps := make([]HostActiveApp, 0, len(appByMainLow))
	for _, app := range appByMainLow {
		if len(app.Processes) > 1 {
			rest := app.Processes[1:]
			sort.Slice(rest, func(i, j int) bool {
				return strings.ToLower(rest[i]) < strings.ToLower(rest[j])
			})
		}
		activeApps = append(activeApps, *app)
	}

	sort.Slice(activeApps, func(i, j int) bool {
		if activeApps[i].ConnCount != activeApps[j].ConnCount {
			return activeApps[i].ConnCount > activeApps[j].ConnCount
		}
		if activeApps[i].ProcessCount != activeApps[j].ProcessCount {
			return activeApps[i].ProcessCount > activeApps[j].ProcessCount
		}
		li := strings.ToLower(activeApps[i].DisplayName)
		lj := strings.ToLower(activeApps[j].DisplayName)
		if li != lj {
			return li < lj
		}
		return strings.ToLower(activeApps[i].MainExe) < strings.ToLower(activeApps[j].MainExe)
	})

	return attributedSockets, activeApps
}

func pickMainProcess(members []EnrichedProcessInfo, rootPIDs map[uint32]bool, sockCount map[uint32]int) EnrichedProcessInfo {
	if len(members) == 1 {
		return members[0]
	}

	// Precompute exe frequency and install root folder name
	exeFreq := make(map[string]int, len(members))
	for _, m := range members {
		exeFreq[strings.ToLower(m.ExeName)]++
	}

	scoreOf := func(m EnrichedProcessInfo) int {
		score := 0
		if !isHelperExecutableName(m.ExeName) {
			score += 100
		}
		if rootPIDs[m.PID] {
			score += 40
		}
		normPath := normalizeWinPath(m.ExePath)
		if normPath != "" {
			depth := strings.Count(normPath, `\`)
			// Shallower exe path (e.g. ...\cursor\Cursor.exe vs ...\cursor\resources\app\bin\rg.exe) wins
			if depth < 20 {
				score += (20 - depth) * 3
			}
			if root := resolveAppInstallRoot(m.ExePath); root != "" {
				rootBase := root[strings.LastIndex(root, `\`)+1:]
				exeBase := strings.ToLower(fallbackDisplayNameFromExe(m.ExeName))
				if exeBase != "" && (exeBase == rootBase || strings.Contains(rootBase, exeBase) || strings.Contains(exeBase, rootBase)) {
					score += 30
				}
			}
		}
		if strings.TrimSpace(m.DisplayName) != "" && !strings.EqualFold(m.DisplayName, fallbackDisplayNameFromExe(m.ExeName)) {
			score += 10
		}
		if exeFreq[strings.ToLower(m.ExeName)] > 1 {
			score += 8
		}
		if sockCount[m.PID] > 0 {
			score += 5
		}
		return score
	}

	best := members[0]
	bestScore := scoreOf(best)
	for _, m := range members[1:] {
		sc := scoreOf(m)
		if sc > bestScore || (sc == bestScore && m.PID < best.PID) {
			best = m
			bestScore = sc
		}
	}
	return best
}

// buildActiveAppsFromSockets synthesizes HostActiveApp entries when only socket entries are available
// (e.g. unit tests injecting a custom collectFn).
func buildActiveAppsFromSockets(sockets []HostSocketEntry) []HostActiveApp {
	byLow := make(map[string]*HostActiveApp)
	pidsByApp := make(map[string]map[uint32]bool)
	for _, s := range sockets {
		name := strings.TrimSpace(s.ProcessName)
		if name == "" {
			continue
		}
		low := strings.ToLower(name)
		app, ok := byLow[low]
		if !ok {
			app = &HostActiveApp{
				AppID:       normalizeAppID(name),
				DisplayName: fallbackDisplayNameFromExe(name),
				MainExe:     name,
				Processes:   []string{name},
			}
			byLow[low] = app
			pidsByApp[low] = map[uint32]bool{}
		}
		app.ConnCount++
		if s.PID > 0 {
			pidsByApp[low][s.PID] = true
		}
		if raw := strings.TrimSpace(s.RawProcess); raw != "" {
			found := false
			for _, p := range app.Processes {
				if strings.EqualFold(p, raw) {
					found = true
					break
				}
			}
			if !found {
				app.Processes = append(app.Processes, raw)
			}
		}
	}

	out := make([]HostActiveApp, 0, len(byLow))
	for low, app := range byLow {
		app.ProcessCount = len(pidsByApp[low])
		if app.ProcessCount == 0 {
			app.ProcessCount = 1
		}
		if len(app.Processes) > 1 {
			rest := app.Processes[1:]
			sort.Slice(rest, func(i, j int) bool {
				return strings.ToLower(rest[i]) < strings.ToLower(rest[j])
			})
		}
		out = append(out, *app)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ConnCount != out[j].ConnCount {
			return out[i].ConnCount > out[j].ConnCount
		}
		return strings.ToLower(out[i].MainExe) < strings.ToLower(out[j].MainExe)
	})
	return out
}
