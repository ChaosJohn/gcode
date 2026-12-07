// Credential resolution tests (ported jcode-provider-env behavior): env
// first, then the configured env file, sanitized secrets, and the safety
// rules for names.
package credentials

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveKeyFromEnv(t *testing.T) {
	t.Setenv("GCODE_HOME", t.TempDir())
	t.Setenv("CSI_API_KEY", "  sk-env  ")
	resolved := ResolveKey("CSI_API_KEY", "")
	if resolved.Value != "sk-env" {
		t.Fatalf("value = %q", resolved.Value)
	}
	if resolved.Source != "env CSI_API_KEY" {
		t.Fatalf("source = %q", resolved.Source)
	}
	// Env wins over the file.
	t.Setenv("GCODE_HOME", filepath.Join(t.TempDir()))
	dir := ConfigDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "providers.env"),
		[]byte("CSI_API_KEY=sk-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	resolved = ResolveKey("CSI_API_KEY", "providers.env")
	if resolved.Value != "sk-env" {
		t.Fatalf("env should win: %q", resolved.Value)
	}
}

func TestResolveKeyFromEnvFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GCODE_HOME", home)
	t.Setenv("CSI_API_KEY", "") // unset for this case
	dir := filepath.Join(home, "config", "gcode")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	contents := "# provider keys\nexport CSI_API_KEY='sk-quoted'\nOTHER=x\n"
	if err := os.WriteFile(filepath.Join(dir, "providers.env"), []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	resolved := ResolveKey("CSI_API_KEY", "providers.env")
	if resolved.Value != "sk-quoted" {
		t.Fatalf("value = %q (quotes/export tolerance)", resolved.Value)
	}
	if !strings.HasPrefix(resolved.Source, "file ") {
		t.Fatalf("source = %q", resolved.Source)
	}
	// A configured env_file is the only file consulted (upstream parity):
	// without env_file the file is ignored.
	os.Unsetenv("CSI_API_KEY")
	if got := ResolveKey("CSI_API_KEY", ""); got.Value != "" {
		t.Fatalf("env_file must be explicit, got %q", got.Value)
	}
}

func TestResolveKeyReportsCheckedLocations(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GCODE_HOME", home)
	t.Setenv("MISSING_KEY", "")
	resolved := ResolveKey("MISSING_KEY", "providers.env")
	if resolved.Value != "" {
		t.Fatalf("value = %q", resolved.Value)
	}
	joined := strings.Join(resolved.Checked, " ")
	if !strings.Contains(joined, "env MISSING_KEY (unset)") ||
		!strings.Contains(joined, "providers.env") {
		t.Fatalf("checked = %v", resolved.Checked)
	}
	// MissingKeyError names the env var, the file, and the keyless options.
	err := MissingKeyError("csi", "CSI_API_KEY", "providers.env", resolved.Checked, true)
	message := err.Error()
	for _, want := range []string{
		`provider "csi"`, "CSI_API_KEY", "providers.env", "auth = \"none\"",
		"requires_api_key = false", "checked:",
	} {
		if !strings.Contains(message, want) {
			t.Fatalf("missing %q in:\n%s", want, message)
		}
	}
}

func TestSanitizeSecret(t *testing.T) {
	cases := map[string]string{
		"  sk-abc  ":               "sk-abc",
		`"sk-abc"`:                 "sk-abc",
		`'sk-abc'`:                 "sk-abc",
		"\uFEFFsk-abc\u200B":       "sk-abc",
		"\t\"sk-abc\"\n":           "sk-abc",
		"sk-abc":                   "sk-abc",
		"\"\u200Bsk-abc\uFEFF\"\n": "sk-abc",
	}
	for raw, want := range cases {
		if got := SanitizeSecret(raw); got != want {
			t.Fatalf("SanitizeSecret(%q) = %q, want %q", raw, got, want)
		}
	}
	if _, ok := CleanValue("  \u200B  "); ok {
		t.Fatal("blank value should not clean to a secret")
	}
}

func TestSafeNames(t *testing.T) {
	for _, ok := range []string{"CSI_API_KEY", "OPENAI_API_KEY_2", "A"} {
		if !IsSafeEnvKeyName(ok) {
			t.Fatalf("%q should be safe", ok)
		}
	}
	for _, bad := range []string{"", "csi_api_key", "CSI-KEY", "CSI KEY", "CSI;rm"} {
		if IsSafeEnvKeyName(bad) {
			t.Fatalf("%q should be unsafe", bad)
		}
	}
	for _, ok := range []string{"providers.env", "keys_env", "a-b.env"} {
		if !IsSafeEnvFileName(ok) {
			t.Fatalf("%q should be safe", ok)
		}
	}
	for _, bad := range []string{"", "../secrets", "a/b", `a\b`, "a b"} {
		if IsSafeEnvFileName(bad) {
			t.Fatalf("%q should be unsafe", bad)
		}
	}
	// Unsafe names are ignored, not treated as paths.
	t.Setenv("GCODE_HOME", t.TempDir())
	resolved := ResolveKey("csi_key", "../escape")
	if resolved.Value != "" {
		t.Fatalf("value = %q", resolved.Value)
	}
	joined := strings.Join(resolved.Checked, " ")
	if !strings.Contains(joined, "invalid name ignored") {
		t.Fatalf("checked = %v", resolved.Checked)
	}
}
