package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// VaultTZSetReq is accepted by POST /svc/tz/set on CairnRoamingSvc.
type VaultTZSetReq struct {
	VaultID       string `json:"vault_id"`
	TargetIANA    string `json:"target_iana"`
	TargetWinTZ   string `json:"target_win_tz"`
	ProfileDir    string `json:"profile_dir,omitempty"`
	DedicatedMode bool   `json:"dedicated_mode"`
}

// VaultTZRestoreReq is accepted by POST /svc/tz/restore on CairnRoamingSvc.
type VaultTZRestoreReq struct {
	VaultID string `json:"vault_id,omitempty"`
	Force   bool   `json:"force,omitempty"`
}

// VaultTZStatusResp is returned by GET /svc/tz/status, POST /svc/tz/set, POST /svc/tz/restore, and POST /svc/tz/self-heal.
type VaultTZStatusResp struct {
	OK            bool          `json:"ok"`
	CurrentWinTZ  string        `json:"current_win_tz,omitempty"`
	CurrentIANA   string        `json:"current_iana,omitempty"`
	Switched      bool          `json:"switched"`
	Healed        bool          `json:"healed,omitempty"`
	RestoredWinTZ string        `json:"restored_win_tz,omitempty"`
	State         *VaultTZState `json:"state,omitempty"`
	Message       string        `json:"message,omitempty"`
	Error         string        `json:"error,omitempty"`
}

// vaultTZOps encapsulates platform timezone operations so unit tests can run 100% isolated
// without ever mutating the host machine's real Windows system timezone.
type vaultTZOps struct {
	getCurrentTZ  func() (string, error)
	setTimezone   func(winTZ string) error
	isChromeAlive func(profileDir string) bool
	nowFn         func() time.Time
}

func defaultVaultTZOps() vaultTZOps {
	return vaultTZOps{
		getCurrentTZ:  GetCurrentWindowsTimezone,
		setTimezone:   SetWindowsTimezoneNative,
		isChromeAlive: IsVaultChromeRunningForProfile,
		nowFn:         time.Now,
	}
}

var (
	vaultTZStateMu sync.Mutex
)

func (s *RoamingServiceServer) vaultTZStatePath() string {
	s.mu.RLock()
	tokPath := s.tokenPath
	s.mu.RUnlock()
	if strings.TrimSpace(tokPath) == "" {
		return GetVaultTZStatePath()
	}
	return filepath.Join(filepath.Dir(tokPath), "vault_tz_state.json")
}

func (s *RoamingServiceServer) effectiveVaultTZOps() vaultTZOps {
	ops := defaultVaultTZOps()
	s.mu.RLock()
	custom := s.vaultTZOpsOvr
	s.mu.RUnlock()
	if custom != nil {
		if custom.getCurrentTZ != nil {
			ops.getCurrentTZ = custom.getCurrentTZ
		}
		if custom.setTimezone != nil {
			ops.setTimezone = custom.setTimezone
		}
		if custom.isChromeAlive != nil {
			ops.isChromeAlive = custom.isChromeAlive
		}
		if custom.nowFn != nil {
			ops.nowFn = custom.nowFn
		}
	}
	return ops
}

// SelfHealVaultTimezone checks vault_tz_state.json on service/helper startup.
// If a previous vault session crashed, lost power, or BSOD'd (state file exists,
// not in dedicated mode, and no Chrome process is running for that profile dir),
// it immediately and silently restores the original Windows timezone and cleans up the state file.
func (s *RoamingServiceServer) SelfHealVaultTimezone() VaultTZStatusResp {
	vaultTZStateMu.Lock()
	defer vaultTZStateMu.Unlock()

	ops := s.effectiveVaultTZOps()
	statePath := s.vaultTZStatePath()

	st, err := ReadVaultTZStateAt(statePath)
	if err != nil {
		cur, _ := ops.getCurrentTZ()
		iana, _ := MapWindowsTimezoneToIANA(cur)
		return VaultTZStatusResp{
			OK:           true,
			CurrentWinTZ: cur,
			CurrentIANA:  iana,
			Switched:     false,
		}
	}

	// Normalize legacy single-entry state into ActiveVaults map.
	if len(st.ActiveVaults) == 0 && (strings.TrimSpace(st.VaultID) != "" || strings.TrimSpace(st.ProfileDir) != "") {
		key := firstNonEmptyStr(strings.TrimSpace(st.VaultID), "default")
		st.ActiveVaults = map[string]VaultTZActiveEntry{
			key: {
				ProfileDir:    st.ProfileDir,
				DedicatedMode: st.DedicatedMode,
				SwitchedAt:    st.SwitchedAt,
			},
		}
	}

	anyDedicated := false
	anyAlive := false
	pruned := false
	for vid, entry := range st.ActiveVaults {
		if entry.DedicatedMode {
			anyDedicated = true
			continue
		}
		if strings.TrimSpace(entry.ProfileDir) != "" && ops.isChromeAlive(entry.ProfileDir) {
			anyAlive = true
		} else {
			delete(st.ActiveVaults, vid)
			pruned = true
		}
	}
	st.DedicatedMode = anyDedicated

	if anyDedicated {
		if pruned {
			_ = WriteVaultTZStateAt(statePath, *st)
		}
		cur, _ := ops.getCurrentTZ()
		iana, _ := MapWindowsTimezoneToIANA(cur)
		return VaultTZStatusResp{
			OK:           true,
			CurrentWinTZ: cur,
			CurrentIANA:  iana,
			Switched:     true,
			State:        st,
			Message:      "专用机常驻模式已开启，保持当前目标时区",
		}
	}

	if anyAlive {
		if pruned {
			_ = WriteVaultTZStateAt(statePath, *st)
		}
		cur, _ := ops.getCurrentTZ()
		iana, _ := MapWindowsTimezoneToIANA(cur)
		return VaultTZStatusResp{
			OK:           true,
			CurrentWinTZ: cur,
			CurrentIANA:  iana,
			Switched:     true,
			State:        st,
			Message:      "安全舱正在运行中，保持目标时区",
		}
	}

	// Orphaned timezone state detected -> restore original timezone silently.
	origTZ := strings.TrimSpace(st.OriginalWinTZ)
	if origTZ == "" {
		_ = RemoveVaultTZStateAt(statePath)
		cur, _ := ops.getCurrentTZ()
		iana, _ := MapWindowsTimezoneToIANA(cur)
		return VaultTZStatusResp{OK: true, CurrentWinTZ: cur, CurrentIANA: iana}
	}

	if setErr := ops.setTimezone(origTZ); setErr != nil {
		cur, _ := ops.getCurrentTZ()
		iana, _ := MapWindowsTimezoneToIANA(cur)
		return VaultTZStatusResp{
			OK:           false,
			CurrentWinTZ: cur,
			CurrentIANA:  iana,
			Switched:     true,
			State:        st,
			Error:        fmt.Sprintf("异常退出自愈恢复原时区(%s)失败: %v", origTZ, setErr),
		}
	}
	_ = RemoveVaultTZStateAt(statePath)
	iana, _ := MapWindowsTimezoneToIANA(origTZ)
	return VaultTZStatusResp{
		OK:            true,
		CurrentWinTZ:  origTZ,
		CurrentIANA:   iana,
		Switched:      false,
		Healed:        true,
		RestoredWinTZ: origTZ,
		Message:       fmt.Sprintf("检测到上次异常退出，已静默恢复原始时区（%s）", origTZ),
	}
}

func (s *RoamingServiceServer) handleVaultTZStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeSvcJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	vaultTZStateMu.Lock()
	defer vaultTZStateMu.Unlock()

	ops := s.effectiveVaultTZOps()
	cur, err := ops.getCurrentTZ()
	if err != nil {
		writeSvcJSON(w, http.StatusInternalServerError, VaultTZStatusResp{
			OK:    false,
			Error: err.Error(),
		})
		return
	}
	iana, _ := MapWindowsTimezoneToIANA(cur)
	st, stErr := ReadVaultTZStateAt(s.vaultTZStatePath())
	resp := VaultTZStatusResp{
		OK:           true,
		CurrentWinTZ: cur,
		CurrentIANA:  iana,
		Switched:     stErr == nil && st != nil,
	}
	if stErr == nil && st != nil {
		resp.State = st
	}
	writeSvcJSON(w, http.StatusOK, resp)
}

func (s *RoamingServiceServer) handleVaultTZSet(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeSvcJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req VaultTZSetReq
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req); err != nil {
		writeSvcJSON(w, http.StatusBadRequest, VaultTZStatusResp{OK: false, Error: "无效的时区切换请求 JSON"})
		return
	}
	req.VaultID = strings.TrimSpace(req.VaultID)
	req.TargetIANA = strings.TrimSpace(req.TargetIANA)
	req.TargetWinTZ = strings.TrimSpace(req.TargetWinTZ)
	req.ProfileDir = strings.TrimSpace(req.ProfileDir)

	if req.TargetWinTZ == "" && req.TargetIANA != "" {
		if mapped, ok := MapIANAToWindowsTimezone(req.TargetIANA); ok {
			req.TargetWinTZ = mapped
		}
	}
	if req.TargetWinTZ == "" || !IsKnownWindowsTimezone(req.TargetWinTZ) {
		writeSvcJSON(w, http.StatusBadRequest, VaultTZStatusResp{
			OK:    false,
			Error: fmt.Sprintf("不支持或未识别的目标时区：%s (%s)", req.TargetIANA, req.TargetWinTZ),
		})
		return
	}

	vaultTZStateMu.Lock()
	defer vaultTZStateMu.Unlock()

	ops := s.effectiveVaultTZOps()
	statePath := s.vaultTZStatePath()

	// Preserve the original (pre-vault) timezone and any other active vaults if a state file already exists.
	origWinTZ := ""
	activeVaults := make(map[string]VaultTZActiveEntry)
	if existing, err := ReadVaultTZStateAt(statePath); err == nil && existing != nil && strings.TrimSpace(existing.OriginalWinTZ) != "" {
		origWinTZ = strings.TrimSpace(existing.OriginalWinTZ)
		for k, v := range existing.ActiveVaults {
			activeVaults[k] = v
		}
		if len(activeVaults) == 0 && (strings.TrimSpace(existing.VaultID) != "" || strings.TrimSpace(existing.ProfileDir) != "") {
			activeVaults[firstNonEmptyStr(strings.TrimSpace(existing.VaultID), "default")] = VaultTZActiveEntry{
				ProfileDir:    existing.ProfileDir,
				DedicatedMode: existing.DedicatedMode,
				SwitchedAt:    existing.SwitchedAt,
			}
		}
	} else {
		cur, err := ops.getCurrentTZ()
		if err != nil {
			writeSvcJSON(w, http.StatusInternalServerError, VaultTZStatusResp{
				OK:    false,
				Error: fmt.Sprintf("读取当前系统时区失败: %v", err),
			})
			return
		}
		origWinTZ = strings.TrimSpace(cur)
	}

	nowStr := ops.nowFn().UTC().Format(time.RFC3339)
	entryKey := firstNonEmptyStr(req.VaultID, "default")
	activeVaults[entryKey] = VaultTZActiveEntry{
		ProfileDir:    req.ProfileDir,
		DedicatedMode: req.DedicatedMode,
		SwitchedAt:    nowStr,
	}
	anyDedicated := false
	for _, e := range activeVaults {
		if e.DedicatedMode {
			anyDedicated = true
			break
		}
	}

	state := VaultTZState{
		VaultID:       req.VaultID,
		ProfileDir:    req.ProfileDir,
		OriginalWinTZ: origWinTZ,
		TargetIANA:    req.TargetIANA,
		TargetWinTZ:   req.TargetWinTZ,
		DedicatedMode: anyDedicated,
		SwitchedAt:    nowStr,
		ActiveVaults:  activeVaults,
	}

	// Atomically persist state BEFORE mutating OS timezone so power loss at any point can self-heal.
	if err := WriteVaultTZStateAt(statePath, state); err != nil {
		writeSvcJSON(w, http.StatusInternalServerError, VaultTZStatusResp{
			OK:    false,
			Error: fmt.Sprintf("落盘时区恢复状态文件失败: %v", err),
		})
		return
	}

	if !strings.EqualFold(origWinTZ, req.TargetWinTZ) || func() bool {
		cur, err := ops.getCurrentTZ()
		return err != nil || !strings.EqualFold(cur, req.TargetWinTZ)
	}() {
		if err := ops.setTimezone(req.TargetWinTZ); err != nil {
			// Roll back state file if timezone switch never took effect and OS is still at original TZ.
			if cur, cErr := ops.getCurrentTZ(); cErr == nil && strings.EqualFold(cur, origWinTZ) {
				_ = RemoveVaultTZStateAt(statePath)
			}
			writeSvcJSON(w, http.StatusInternalServerError, VaultTZStatusResp{
				OK:    false,
				Error: fmt.Sprintf("切换原生系统时区失败: %v", err),
			})
			return
		}
	}

	cur, _ := ops.getCurrentTZ()
	iana := req.TargetIANA
	if iana == "" {
		iana, _ = MapWindowsTimezoneToIANA(cur)
	}
	writeSvcJSON(w, http.StatusOK, VaultTZStatusResp{
		OK:           true,
		CurrentWinTZ: cur,
		CurrentIANA:  iana,
		Switched:     true,
		State:        &state,
		Message:      fmt.Sprintf("已原生切换系统时区至 %s（原时区 %s 已落盘待恢复）", req.TargetWinTZ, origWinTZ),
	})
}

func (s *RoamingServiceServer) handleVaultTZRestore(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeSvcJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req VaultTZRestoreReq
	_ = json.NewDecoder(io.LimitReader(r.Body, 8*1024)).Decode(&req)

	vaultTZStateMu.Lock()
	defer vaultTZStateMu.Unlock()

	ops := s.effectiveVaultTZOps()
	statePath := s.vaultTZStatePath()

	st, err := ReadVaultTZStateAt(statePath)
	if err != nil {
		cur, _ := ops.getCurrentTZ()
		iana, _ := MapWindowsTimezoneToIANA(cur)
		writeSvcJSON(w, http.StatusOK, VaultTZStatusResp{
			OK:           true,
			CurrentWinTZ: cur,
			CurrentIANA:  iana,
			Switched:     false,
			Message:      "当前无待恢复的时区状态",
		})
		return
	}

	if !req.Force {
		// Normalize legacy single-entry state into ActiveVaults map.
		if len(st.ActiveVaults) == 0 && (strings.TrimSpace(st.VaultID) != "" || strings.TrimSpace(st.ProfileDir) != "") {
			st.ActiveVaults = map[string]VaultTZActiveEntry{
				firstNonEmptyStr(strings.TrimSpace(st.VaultID), "default"): {
					ProfileDir:    st.ProfileDir,
					DedicatedMode: st.DedicatedMode,
					SwitchedAt:    st.SwitchedAt,
				},
			}
		}
		if req.VaultID != "" {
			if ent, exists := st.ActiveVaults[req.VaultID]; exists && ent.DedicatedMode {
				// Dedicated vault stays registered; do not restore.
				cur, _ := ops.getCurrentTZ()
				iana, _ := MapWindowsTimezoneToIANA(cur)
				writeSvcJSON(w, http.StatusOK, VaultTZStatusResp{
					OK:           true,
					CurrentWinTZ: cur,
					CurrentIANA:  iana,
					Switched:     true,
					State:        st,
					Message:      "专用机常驻模式已开启，保留当前目标时区",
				})
				return
			}
			delete(st.ActiveVaults, req.VaultID)
		}
		anyDedicated := false
		anyAlive := false
		for vid, entry := range st.ActiveVaults {
			if entry.DedicatedMode {
				anyDedicated = true
				continue
			}
			if strings.TrimSpace(entry.ProfileDir) != "" && ops.isChromeAlive(entry.ProfileDir) {
				anyAlive = true
			} else {
				delete(st.ActiveVaults, vid)
			}
		}
		st.DedicatedMode = anyDedicated
		if anyDedicated || anyAlive {
			_ = WriteVaultTZStateAt(statePath, *st)
			cur, _ := ops.getCurrentTZ()
			iana, _ := MapWindowsTimezoneToIANA(cur)
			msg := "仍有其他安全舱在运行中，保持当前目标时区"
			if anyDedicated {
				msg = "专用机常驻模式已开启，保留当前目标时区"
			}
			writeSvcJSON(w, http.StatusOK, VaultTZStatusResp{
				OK:           true,
				CurrentWinTZ: cur,
				CurrentIANA:  iana,
				Switched:     true,
				State:        st,
				Message:      msg,
			})
			return
		}
	}

	origWinTZ := strings.TrimSpace(st.OriginalWinTZ)
	if origWinTZ != "" {
		if err := ops.setTimezone(origWinTZ); err != nil {
			writeSvcJSON(w, http.StatusInternalServerError, VaultTZStatusResp{
				OK:    false,
				State: st,
				Error: fmt.Sprintf("恢复原始系统时区(%s)失败: %v", origWinTZ, err),
			})
			return
		}
	}
	_ = RemoveVaultTZStateAt(statePath)
	cur, _ := ops.getCurrentTZ()
	iana, _ := MapWindowsTimezoneToIANA(cur)
	writeSvcJSON(w, http.StatusOK, VaultTZStatusResp{
		OK:            true,
		CurrentWinTZ:  cur,
		CurrentIANA:   iana,
		Switched:      false,
		RestoredWinTZ: origWinTZ,
		Message:       fmt.Sprintf("已静默恢复原始系统时区（%s）", origWinTZ),
	})
}

func (s *RoamingServiceServer) handleVaultTZSelfHeal(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeSvcJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	resp := s.SelfHealVaultTimezone()
	code := http.StatusOK
	if !resp.OK {
		code = http.StatusInternalServerError
	}
	writeSvcJSON(w, code, resp)
}

func (c *RoamingServiceClient) doVaultTZJSON(ctx context.Context, method, path string, body any) (VaultTZStatusResp, error) {
	tok, err := c.readToken()
	if err != nil {
		return VaultTZStatusResp{}, err
	}
	var bodyReader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return VaultTZStatusResp{}, err
		}
		bodyReader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bodyReader)
	if err != nil {
		return VaultTZStatusResp{}, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return VaultTZStatusResp{}, err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return VaultTZStatusResp{}, err
	}
	var out VaultTZStatusResp
	_ = json.Unmarshal(raw, &out)
	if resp.StatusCode != http.StatusOK {
		if strings.TrimSpace(out.Error) != "" {
			return out, errors.New(out.Error)
		}
		return out, fmt.Errorf("后台服务返回 HTTP %d", resp.StatusCode)
	}
	return out, nil
}

func (c *RoamingServiceClient) GetVaultTZStatus(ctx context.Context) (VaultTZStatusResp, error) {
	return c.doVaultTZJSON(ctx, http.MethodGet, "/svc/tz/status", nil)
}

func (c *RoamingServiceClient) SetVaultTZ(ctx context.Context, req VaultTZSetReq) (VaultTZStatusResp, error) {
	return c.doVaultTZJSON(ctx, http.MethodPost, "/svc/tz/set", req)
}

func (c *RoamingServiceClient) RestoreVaultTZ(ctx context.Context, req VaultTZRestoreReq) (VaultTZStatusResp, error) {
	return c.doVaultTZJSON(ctx, http.MethodPost, "/svc/tz/restore", req)
}

func (c *RoamingServiceClient) SelfHealVaultTZ(ctx context.Context) (VaultTZStatusResp, error) {
	return c.doVaultTZJSON(ctx, http.MethodPost, "/svc/tz/self-heal", nil)
}

// Helper wrappers using default CairnRoamingSvc loopback endpoint.
func QueryRoamingServiceTZStatus(ctx context.Context) (VaultTZStatusResp, error) {
	return NewRoamingServiceClient("", "").GetVaultTZStatus(ctx)
}

func CallRoamingServiceSetTZ(ctx context.Context, req VaultTZSetReq) (VaultTZStatusResp, error) {
	return NewRoamingServiceClient("", "").SetVaultTZ(ctx, req)
}

func CallRoamingServiceRestoreTZ(ctx context.Context, req VaultTZRestoreReq) (VaultTZStatusResp, error) {
	return NewRoamingServiceClient("", "").RestoreVaultTZ(ctx, req)
}

func CallRoamingServiceSelfHealTZ(ctx context.Context) (VaultTZStatusResp, error) {
	return NewRoamingServiceClient("", "").SelfHealVaultTZ(ctx)
}

// IsVaultTZStatePresentOnDisk returns whether a persisted vault_tz_state.json exists.
func IsVaultTZStatePresentOnDisk() bool {
	_, err := os.Stat(GetVaultTZStatePath())
	return err == nil
}
