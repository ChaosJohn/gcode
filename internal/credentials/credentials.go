// Package credentials ports jcode-provider-env: resolve a named provider's
// API key from the process environment first, then from an env file in the
// config directory (upstream `load_api_key_from_env_or_config`). Secret
// values are sanitized (Unicode invisible characters and one layer of
// surrounding quotes) so a copy-pasted key stops failing mysteriously.
package credentials

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

// sanitizeBoundary reports whether r is an invisible character that must be
// stripped from the edges of a secret (upstream is_invisible_boundary_char).
func sanitizeBoundary(r rune) bool {
	switch r {
	case '\u200B', '\u200C', '\u200D', '\u2060', '\uFEFF':
		return true
	}
	return unicode.IsSpace(r)
}

// SanitizeSecret strips leading/trailing invisible characters and one layer
// of surrounding quotes (upstream sanitize_secret_value).
func SanitizeSecret(raw string) string {
	trimmed := strings.TrimFunc(raw, sanitizeBoundary)
	trimmed = strings.Trim(trimmed, `"`)
	trimmed = strings.Trim(trimmed, `'`)
	return strings.TrimFunc(trimmed, sanitizeBoundary)
}

// CleanValue sanitizes a loaded value and returns ok=false when nothing is
// left (upstream clean_loaded_value).
func CleanValue(raw string) (string, bool) {
	cleaned := SanitizeSecret(raw)
	if cleaned == "" {
		return "", false
	}
	return cleaned, true
}

// IsSafeEnvKeyName reports whether name is a plain upper-case env var name
// (upstream is_safe_env_key_name).
func IsSafeEnvKeyName(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		if r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' {
			continue
		}
		return false
	}
	return true
}

// IsSafeEnvFileName reports whether name is a bare file name, never a path
// (upstream is_safe_env_file_name).
func IsSafeEnvFileName(name string) bool {
	if name == "" || strings.ContainsAny(name, `/\`) {
		return false
	}
	for _, r := range name {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
			r == '_' || r == '-' || r == '.' {
			continue
		}
		return false
	}
	return true
}

// ConfigDir is the directory env files live in (upstream app_config_dir:
// $JCODE_HOME/config/jcode → $GCODE_HOME/config/gcode).
func ConfigDir() string {
	home := os.Getenv("GCODE_HOME")
	if home == "" {
		home = filepath.Join(os.Getenv("HOME"), ".gcode")
	}
	return filepath.Join(home, "config", "gcode")
}

// EnvFilePaths lists the candidate env-file locations for name: the config
// dir (upstream) first, then the gcode home root as a convenience.
func EnvFilePaths(name string) []string {
	home := os.Getenv("GCODE_HOME")
	if home == "" {
		home = filepath.Join(os.Getenv("HOME"), ".gcode")
	}
	return []string{filepath.Join(ConfigDir(), name), filepath.Join(home, name)}
}

// Lookup reads key from one env file, tolerating blank lines, `#` comments
// and a leading `export ` (the last is an additive tolerance over upstream's
// strict `KEY=` prefix).
func Lookup(path, key string) (string, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	prefix := key + "="
	exportPrefix := "export " + key + "="
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimRight(line, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		value := ""
		switch {
		case strings.HasPrefix(trimmed, prefix):
			value = strings.TrimPrefix(trimmed, prefix)
		case strings.HasPrefix(trimmed, exportPrefix):
			value = strings.TrimPrefix(trimmed, exportPrefix)
		default:
			continue
		}
		if cleaned, ok := CleanValue(value); ok {
			return cleaned, true
		}
	}
	return "", false
}

// Resolution reports where a key came from.
type Resolution struct {
	Value  string
	Source string
	// Checked lists the places that were consulted and missed.
	Checked []string
}

// ResolveKey ports load_api_key_from_env_or_config: process env first, then
// the env file. Unsafe names are ignored the way upstream ignores them.
func ResolveKey(envKey, envFile string) Resolution {
	result := Resolution{}
	if envKey != "" {
		if !IsSafeEnvKeyName(envKey) {
			result.Checked = append(result.Checked,
				fmt.Sprintf("env %s (invalid name ignored)", envKey))
		} else if value, ok := CleanValue(os.Getenv(envKey)); ok {
			result.Value = value
			result.Source = "env " + envKey
			return result
		} else {
			result.Checked = append(result.Checked, "env "+envKey+" (unset)")
		}
	}
	if envFile == "" {
		return result
	}
	if !IsSafeEnvFileName(envFile) {
		result.Checked = append(result.Checked,
			fmt.Sprintf("file %s (invalid name ignored)", envFile))
		return result
	}
	keyName := envKey
	if keyName == "" {
		// Without api_key_env there is no variable to look for.
		return result
	}
	for _, path := range EnvFilePaths(envFile) {
		if value, ok := Lookup(path, keyName); ok {
			result.Value = value
			result.Source = fmt.Sprintf("file %s", path)
			return result
		}
		result.Checked = append(result.Checked, "file "+path+" (no "+keyName+")")
	}
	return result
}

// MissingKeyError builds the actionable error shown when a named provider
// has no key (the message users hit when only api_key_env is configured but
// the variable is not exported in the shell running gcode).
func MissingKeyError(name, envKey, envFile string, checked []string, requiresKey bool) error {
	var detail []string
	if envKey != "" {
		detail = append(detail, fmt.Sprintf("api_key_env %q is not set", envKey))
	}
	if envFile != "" {
		detail = append(detail, fmt.Sprintf("env_file %q has no entry", envFile))
	}
	if len(detail) == 0 {
		detail = append(detail, "no api_key, api_key_env, or env_file configured")
	}
	hint := fmt.Sprintf(
		"provider %q: no api key — %s. Fix: export %s=… , write %s=… into %s, "+
			"set api_key = \"…\", or set auth = \"none\" / requires_api_key = false "+
			"for a keyless local endpoint",
		name, strings.Join(detail, "; "), fallbackName(envKey), fallbackName(envKey),
		fallbackFile(envFile))
	if len(checked) > 0 {
		hint += " [checked: " + strings.Join(checked, ", ") + "]"
	}
	return fmt.Errorf("%s", hint)
}

func fallbackName(envKey string) string {
	if envKey == "" {
		return "API_KEY"
	}
	return envKey
}

func fallbackFile(envFile string) string {
	if envFile == "" {
		return filepath.Join(ConfigDir(), "providers.env")
	}
	return filepath.Join(ConfigDir(), envFile)
}
