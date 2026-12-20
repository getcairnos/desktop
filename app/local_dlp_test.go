package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestLocalDLP_SanitizeAndRestoreAllCategories(t *testing.T) {
	shield := NewLocalDLPShield(DefaultLocalDLPConfig())

	input := strings.Join([]string{
		"OpenAI: sk-1234567890abcdef1234",
		"Google: AIzaSyD1234567890abcdef12345678",
		"GitHub: ghp_1234567890abcdefghij123456",
		"Slack: xoxb-1234567890-abcdef123456",
		"AWS: AKIA1234567890ABCDEF",
		"Auth: Bearer eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.payload.sig",
		`config password="MySuperSecretPass123"`,
		`api_key=sk-1234567890abcdef1234`,
		"Contact: alice.dev@example.com, phones: 13800138000,13912345678, not-a-phone: 1234567890123",
		`WinPath: C:\Users\alice\Documents\report.md`,
		"MacPath: /Users/bob/workspace/notes.txt",
	}, "\n")

	sanitized, sess, hits := shield.Sanitize(input)
	if hits < 11 {
		t.Fatalf("expected at least 11 DLP hits, got %d; sanitized:\n%s", hits, sanitized)
	}
	if shield.InterceptedCount() != int64(hits) {
		t.Fatalf("expected InterceptedCount=%d, got %d", hits, shield.InterceptedCount())
	}

	mustNotContain := []string{
		"sk-1234567890abcdef1234",
		"AIzaSyD1234567890abcdef12345678",
		"ghp_1234567890abcdefghij123456",
		"xoxb-1234567890-abcdef123456",
		"AKIA1234567890ABCDEF",
		"eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9",
		"MySuperSecretPass123",
		"alice.dev@example.com",
		"13800138000",
		"13912345678",
		`\Users\alice\`,
		"/Users/bob/",
	}
	for _, secret := range mustNotContain {
		if strings.Contains(sanitized, secret) {
			t.Errorf("sanitized output still contains sensitive value %q:\n%s", secret, sanitized)
		}
	}

	// Ensure key names and non-phone numbers remain intact.
	if !strings.Contains(sanitized, `password="`) {
		t.Errorf("expected key name password= to be preserved:\n%s", sanitized)
	}
	if !strings.Contains(sanitized, "1234567890123") {
		t.Errorf("expected 13-digit number not to be falsely masked as CN phone:\n%s", sanitized)
	}
	if !strings.Contains(sanitized, "{{DLP_API_KEY_1}}") ||
		!strings.Contains(sanitized, "{{DLP_TOKEN_1}}") ||
		!strings.Contains(sanitized, "{{DLP_SECRET_1}}") ||
		!strings.Contains(sanitized, "{{DLP_EMAIL_1}}") ||
		!strings.Contains(sanitized, "{{DLP_PHONE_1}}") ||
		!strings.Contains(sanitized, "{{DLP_USER_1}}") {
		t.Errorf("missing expected DLP placeholders in:\n%s", sanitized)
	}

	// Verify exact reversible restoration.
	restored := sess.Restore(sanitized)
	if restored != input {
		t.Fatalf("restored text does not match original.\nwant:\n%s\ngot:\n%s", input, restored)
	}
}

func TestLocalDLP_AlwaysMaskSecretsWhenDisabled(t *testing.T) {
	shield := NewLocalDLPShield(LocalDLPConfig{
		Enabled:           false,
		AlwaysMaskSecrets: true,
		MaskPII:           true,
		MaskUserPaths:     true,
	})

	input := "key=sk-abcdef1234567890 email=test@example.com phone=13800138000 path=/Users/carol/app"
	out, hits := shield.SanitizeText(input)
	if hits != 1 {
		t.Fatalf("expected exactly 1 hit (secret only), got %d; out=%s", hits, out)
	}
	if strings.Contains(out, "sk-abcdef1234567890") {
		t.Fatalf("secret should still be masked when AlwaysMaskSecrets=true")
	}
	if !strings.Contains(out, "test@example.com") || !strings.Contains(out, "13800138000") || !strings.Contains(out, "/Users/carol/app") {
		t.Fatalf("PII and user path should not be masked when Enabled=false; out=%s", out)
	}

	// Turning both off disables all redaction.
	shield.SetConfig(LocalDLPConfig{
		Enabled:           false,
		AlwaysMaskSecrets: false,
	})
	out2, hits2 := shield.SanitizeText(input)
	if hits2 != 0 || out2 != input {
		t.Fatalf("expected zero redaction when both Enabled and AlwaysMaskSecrets are false")
	}
}

func TestLocalDLP_MultiFileConsistentSessionAndZeroJSONLeak(t *testing.T) {
	shield := NewLocalDLPShield(DefaultLocalDLPConfig())
	files := map[string]string{
		"a.csv": "name,phone,email\nAlice,13912345678,alice@corp.test\n",
		"b.md":  "Contact: 13912345678 or alice@corp.test with key sk-proj1234567890abcdef",
	}
	masked, sess, hits := shield.SanitizeFiles(files)
	if hits < 5 {
		t.Fatalf("expected at least 5 hits across 2 files, got %d", hits)
	}
	// Identical sensitive values across files MUST map to the exact same placeholder.
	if !strings.Contains(masked["a.csv"], "{{DLP_PHONE_1}}") || !strings.Contains(masked["b.md"], "{{DLP_PHONE_1}}") {
		t.Fatalf("expected consistent phone placeholder across files: a=%q b=%q", masked["a.csv"], masked["b.md"])
	}
	if !strings.Contains(masked["a.csv"], "{{DLP_EMAIL_1}}") || !strings.Contains(masked["b.md"], "{{DLP_EMAIL_1}}") {
		t.Fatalf("expected consistent email placeholder across files: a=%q b=%q", masked["a.csv"], masked["b.md"])
	}
	// 1:1 RestoreFiles must reproduce original contents exactly.
	restored := sess.RestoreFiles(masked)
	for name, orig := range files {
		if restored[name] != orig {
			t.Fatalf("restored[%s] mismatch:\nwant: %q\ngot:  %q", name, orig, restored[name])
		}
	}
	// Serializing DLPSession to JSON must NEVER leak any secret or mapping.
	raw, err := json.Marshal(sess)
	if err != nil {
		t.Fatalf("json.Marshal(sess) error: %v", err)
	}
	if string(raw) != "{}" || strings.Contains(string(raw), "13912345678") || strings.Contains(string(raw), "sk-proj") {
		t.Fatalf("DLPSession JSON marshaling leaked mapping: %s", string(raw))
	}
}

func TestLocalDLP_WindowsPathVariantsAndKVBrackets(t *testing.T) {
	shield := NewLocalDLPShield(DefaultLocalDLPConfig())

	input := strings.Join([]string{
		`slash: C:/Users/alice/Documents/notes.txt`,
		`json_escaped: {"dir":"C:\\Users\\bob\\AppData\\Local"}`,
		`unquoted_obj: {password=abc12345}`,
		`unquoted_arr: [secret=xyz987654]`,
	}, "\n")

	sanitized, sess, hits := shield.Sanitize(input)
	if hits < 4 {
		t.Fatalf("expected at least 4 DLP hits, got %d; sanitized:\n%s", hits, sanitized)
	}
	for _, leaked := range []string{"alice", "bob", "abc12345", "xyz987654"} {
		if strings.Contains(sanitized, leaked) {
			t.Errorf("sanitized output leaked %q:\n%s", leaked, sanitized)
		}
	}
	if !strings.Contains(sanitized, "{password={{DLP_SECRET_1}}}") {
		t.Errorf("expected closing '}' to be preserved after unquoted KV secret, got:\n%s", sanitized)
	}
	if !strings.Contains(sanitized, "[secret={{DLP_SECRET_2}}]") {
		t.Errorf("expected closing ']' to be preserved after unquoted KV secret, got:\n%s", sanitized)
	}
	if !strings.Contains(sanitized, "C:/Users/{{DLP_USER_1}}/Documents/notes.txt") {
		t.Errorf("expected forward-slash Windows user path to be masked, got:\n%s", sanitized)
	}
	if !strings.Contains(sanitized, `C:\\Users\\{{DLP_USER_2}}\\AppData\\Local`) {
		t.Errorf("expected JSON-escaped Windows user path to be masked, got:\n%s", sanitized)
	}
	if restored := sess.Restore(sanitized); restored != input {
		t.Fatalf("reversible restore mismatch:\nwant:\n%s\ngot:\n%s", input, restored)
	}
}
