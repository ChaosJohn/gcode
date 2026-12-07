// Named-provider assembly: config table selection, env key fallback, wire
// mode mapping, and error surfaces.
package appcore

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ChaosJohn/gcode/internal/base/config"
	"github.com/ChaosJohn/gcode/internal/provider"
)

func TestBuildNamedOpenAICompatible(t *testing.T) {
	t.Setenv("GCODE_PROVIDER", "deepseek")
	t.Setenv("OPENAI_API_KEY", "")
	named := config.NamedProviderConfig{
		ProviderType: config.NamedProviderOpenAICompatible,
		BaseURL:      "https://api.deepseek.test/v1",
		APIKeyEnv:    strPtrConfig("DEEPSEEK_KEY"),
		API:          strPtrConfig("chat-completions"),
		DefaultModel: strPtrConfig("deepseek-chat"),
	}
	// Missing key is a clean error.
	if _, err := BuildProvider(configWithNamed("deepseek", named), "s"); err == nil ||
		!strings.Contains(err.Error(), "no api key") {
		t.Fatalf("missing key: %v", err)
	}
	t.Setenv("DEEPSEEK_KEY", "sk-test")
	prov, err := BuildProvider(configWithNamed("deepseek", named), "s")
	if err != nil {
		t.Fatal(err)
	}
	if prov.Name() != "codex" {
		t.Fatalf("adapter name: %s", prov.Name())
	}
	if prov.Model() != "deepseek-chat" {
		t.Fatalf("model: %s", prov.Model())
	}
}

// The GCODE_PROVIDER selector matches a providers table key without
// provider_type (defaults to openai-compatible).
func TestProviderSelectorMatchesNamedTable(t *testing.T) {
	t.Setenv("GCODE_PROVIDER", "mygateway")
	t.Setenv("OPENAI_API_KEY", "sk-gw")
	t.Setenv("GCODE_HOME", t.TempDir())
	cfg := config.Default()
	cfg.Providers["mygateway"] = config.NamedProviderConfig{
		BaseURL: "https://gw.test/v1",
	}
	prov, err := BuildProvider(cfg, "s")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := prov.(*provider.OpenAI); !ok {
		t.Fatalf("adapter type: %T", prov)
	}
}

// A claude-compatible named table falls through to the Claude chain.
func TestNamedAnthropicCompatible(t *testing.T) {
	t.Setenv("GCODE_HOME", t.TempDir())
	t.Setenv("JCODE_HOME", filepath.Join(t.TempDir(), "absent"))
	named := config.NamedProviderConfig{ProviderType: config.NamedProviderAnthropicCompatible}
	prov, err := BuildProvider(configWithNamed("myclaude", named), "s")
	// Type dispatch: anthropic-compatible routes to the claude adapter
	// (credentials resolve lazily at request time).
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	if prov.Name() != "claude" {
		t.Fatalf("adapter: %s", prov.Name())
	}
}

func configWithNamed(name string, named config.NamedProviderConfig) *config.Config {
	cfg := config.Default()
	cfg.Providers[name] = named
	return cfg
}

func strPtrConfig(s string) *string { return &s }

var _ = os.Environ

// A nil config (parse failure) must error, not panic.
func TestBuildProviderNilConfig(t *testing.T) {
	if _, err := BuildProvider(nil, "s-1"); err == nil {
		t.Fatal("nil config should error")
	} else if !strings.Contains(err.Error(), "config") {
		t.Fatalf("error = %v", err)
	}
}

// Named-provider key resolution: env, env file, keyless endpoints, and the
// actionable error the user hit ("no api key" with only api_key_env set).
func TestNamedProviderCredentialModes(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GCODE_HOME", home)
	t.Setenv("CSI_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")

	named := func(envKey string) config.NamedProviderConfig {
		base := "https://example.test/v1"
		return config.NamedProviderConfig{
			ProviderType: "openai-compatible",
			BaseURL:      base,
			APIKeyEnv:    &envKey,
		}
	}

	// 1) Missing key: error names the variable and the keyless escape hatch.
	_, err := buildNamedProvider("csi", named("CSI_API_KEY"), "")
	if err == nil {
		t.Fatal("expected a missing-key error")
	}
	for _, want := range []string{"csi", "CSI_API_KEY", `auth = "none"`} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("missing %q in: %v", want, err)
		}
	}

	// 2) Key from the environment.
	t.Setenv("CSI_API_KEY", "sk-env")
	if _, err := buildNamedProvider("csi", named("CSI_API_KEY"), ""); err != nil {
		t.Fatalf("env key: %v", err)
	}

	// 3) Key from the configured env file (env unset).
	t.Setenv("CSI_API_KEY", "")
	dir := filepath.Join(home, "config", "gcode")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "providers.env"),
		[]byte("CSI_API_KEY=sk-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fileEnv := "providers.env"
	fromFile := named("CSI_API_KEY")
	fromFile.EnvFile = &fileEnv
	if _, err := buildNamedProvider("csi", fromFile, ""); err != nil {
		t.Fatalf("env file key: %v", err)
	}

	// 4) Keyless local endpoint via auth = none.
	keyless := config.NamedProviderConfig{
		ProviderType: "openai-compatible",
		BaseURL:      "http://127.0.0.1:1234/v1",
		Auth:         config.NamedAuthNone,
	}
	if _, err := buildNamedProvider("local", keyless, ""); err != nil {
		t.Fatalf("keyless: %v", err)
	}

	// 5) requires_api_key = false behaves like auth = none.
	noKey := false
	optional := config.NamedProviderConfig{
		ProviderType:   "openai-compatible",
		BaseURL:        "http://127.0.0.1:1234/v1",
		RequiresAPIKey: &noKey,
	}
	if _, err := buildNamedProvider("optional", optional, ""); err != nil {
		t.Fatalf("requires_api_key=false: %v", err)
	}

	// 6) header auth requires auth_header.
	headerMode := config.NamedProviderConfig{
		ProviderType: "openai-compatible",
		BaseURL:      "https://example.test/v1",
		Auth:         config.NamedAuthHeader,
	}
	if _, err := buildNamedProvider("hdr", headerMode, ""); err == nil ||
		!strings.Contains(err.Error(), "auth_header") {
		t.Fatalf("header auth: %v", err)
	}
}
