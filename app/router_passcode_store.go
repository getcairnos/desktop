package main

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const routerPasscodeFileName = "router_passcode.dat"

// SavedRouterPasscode stores the auto-generated (or user-set) router admin passcode
// strictly in the local user data directory with 0600 permissions.
// NEVER emit this value into any log file, wizard log, or diagnostic bundle.
type SavedRouterPasscode struct {
	Passcode  string `json:"passcode"`
	GatewayIP string `json:"gateway_ip,omitempty"`
	Model     string `json:"model,omitempty"`
	UpdatedAt string `json:"updated_at"`
}

func GetRouterPasscodeStorePathWithEnv(env PathsEnv) string {
	if la := strings.TrimSpace(env.LocalAppData); la != "" {
		return filepath.Join(la, AppNameEN, routerPasscodeFileName)
	}
	return filepath.Join(filepath.Dir(GetPairingCachePath()), routerPasscodeFileName)
}

func GetRouterPasscodeStorePath() string {
	return GetRouterPasscodeStorePathWithEnv(DefaultPathsEnv())
}

// GenerateAutoRouterPasscode generates a per-device unique, human-readable strong password
// in the format Cairn-XXXX-XXXX containing uppercase letters, lowercase letters, and digits
// (excluding visually ambiguous characters 0/O/1/I/l).
func GenerateAutoRouterPasscode() (string, error) {
	const (
		upperChars = "ABCDEFGHJKLMNPQRSTUVWXYZ"
		lowerChars = "abcdefghijkmnpqrstuvwxyz"
		digitChars = "23456789"
		allChars   = upperChars + lowerChars + digitChars
	)
	pick := func(alphabet string) (byte, error) {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		if err != nil {
			return 0, err
		}
		return alphabet[n.Int64()], nil
	}

	// Guarantee at least one uppercase, one lowercase, and one digit in the 8 random chars
	raw := make([]byte, 8)
	var err error
	if raw[0], err = pick(upperChars); err != nil {
		return "", err
	}
	if raw[1], err = pick(lowerChars); err != nil {
		return "", err
	}
	if raw[2], err = pick(digitChars); err != nil {
		return "", err
	}
	for i := 3; i < len(raw); i++ {
		if raw[i], err = pick(allChars); err != nil {
			return "", err
		}
	}
	// Fisher-Yates shuffle using crypto/rand
	for i := len(raw) - 1; i > 0; i-- {
		jBig, sErr := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if sErr != nil {
			return "", sErr
		}
		j := int(jBig.Int64())
		raw[i], raw[j] = raw[j], raw[i]
	}

	pw := fmt.Sprintf("Cairn-%s-%s", string(raw[:4]), string(raw[4:]))
	if err := validateCairnOSAdminPassword(pw); err != nil {
		return "", err
	}
	return pw, nil
}

func SaveRouterPasscodeAt(path string, rec SavedRouterPasscode) error {
	cleanPath := strings.TrimSpace(path)
	if cleanPath == "" {
		return fmt.Errorf("empty router passcode store path")
	}
	if err := validateCairnOSAdminPassword(rec.Passcode); err != nil {
		return err
	}
	if strings.TrimSpace(rec.UpdatedAt) == "" {
		rec.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	if err := os.MkdirAll(filepath.Dir(cleanPath), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	tmp := cleanPath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := atomicReplaceFile(tmp, cleanPath); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	_ = os.Chmod(cleanPath, 0o600)
	return nil
}

func ReadRouterPasscodeAt(path string) (*SavedRouterPasscode, error) {
	cleanPath := strings.TrimSpace(path)
	if cleanPath == "" {
		return nil, os.ErrNotExist
	}
	raw, err := os.ReadFile(cleanPath)
	if err != nil {
		return nil, err
	}
	var rec SavedRouterPasscode
	if err := json.Unmarshal(stripUTF8BOM(raw), &rec); err != nil {
		return nil, err
	}
	if strings.TrimSpace(rec.Passcode) == "" {
		return nil, os.ErrNotExist
	}
	return &rec, nil
}

func (wp *WebPanelServer) resolvedRouterPasscodePath() string {
	return GetRouterPasscodeStorePathWithEnv(wp.resolveOnboardEnv())
}

// handleSettingsRouterPasscode returns metadata (saved/path/gateway_ip/updated_at) ONLY — never plaintext passcode on GET.
func (wp *WebPanelServer) handleSettingsRouterPasscode(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, false) {
		return
	}
	p := wp.resolvedRouterPasscodePath()
	rec, err := ReadRouterPasscodeAt(p)
	if err != nil || rec == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":    true,
			"saved": false,
			"path":  p,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"saved":      true,
		"path":       p,
		"gateway_ip": rec.GatewayIP,
		"model":      rec.Model,
		"updated_at": rec.UpdatedAt,
	})
}

// handleSettingsRouterPasscodeReveal returns the locally saved router passcode strictly over
// same-origin POST application/json from 127.0.0.1 so user can view or copy it in Settings / Done card.
func (wp *WebPanelServer) handleSettingsRouterPasscodeReveal(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, true) {
		return
	}
	p := wp.resolvedRouterPasscodePath()
	rec, err := ReadRouterPasscodeAt(p)
	if err != nil || rec == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{
			"ok":    false,
			"saved": false,
			"path":  p,
			"error": "本机尚未保存路由器管理密码",
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"saved":      true,
		"passcode":   rec.Passcode,
		"path":       p,
		"gateway_ip": rec.GatewayIP,
		"model":      rec.Model,
		"updated_at": rec.UpdatedAt,
	})
}
