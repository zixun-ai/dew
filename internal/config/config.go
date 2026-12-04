package config

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Config holds user preferences persisted at ~/.config/dew/config.toml.
type Config struct {
	Pinned []string
}

// DefaultPath returns ~/.config/dew/config.toml.
func DefaultPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".", ".config", "dew", "config.toml")
	}
	return filepath.Join(home, ".config", "dew", "config.toml")
}

// Load reads config from path. Missing file returns an empty Config with nil error.
func Load(path string) (Config, error) {
	if path == "" {
		path = DefaultPath()
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return Config{}, nil
		}
		return Config{}, fmt.Errorf("read config %s: %w", path, err)
	}
	return ParseTOML(string(data))
}

// Save writes cfg atomically to path in clean TOML format.
func Save(path string, cfg Config) error {
	if path == "" {
		path = DefaultPath()
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}
	content := FormatTOML(cfg)
	tmp, err := os.CreateTemp(dir, ".config-*.toml")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.WriteString(content); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, path)
}

// PinnedSet returns a lowercase lookup map for engine matching.
func (c Config) PinnedSet() map[string]bool {
	m := make(map[string]bool, len(c.Pinned))
	for _, p := range c.Pinned {
		k := strings.ToLower(strings.TrimSpace(p))
		if k != "" {
			m[k] = true
		}
	}
	return m
}

// Pin adds name to Pinned (case-insensitive dedup). Returns true if added.
func (c *Config) Pin(name string) bool {
	clean := strings.TrimSpace(name)
	if clean == "" {
		return false
	}
	low := strings.ToLower(clean)
	for _, existing := range c.Pinned {
		if strings.ToLower(existing) == low {
			return false
		}
	}
	c.Pinned = append(c.Pinned, clean)
	sort.Slice(c.Pinned, func(i, j int) bool {
		return strings.ToLower(c.Pinned[i]) < strings.ToLower(c.Pinned[j])
	})
	return true
}

// Unpin removes name from Pinned (case-insensitive). Returns true if removed.
func (c *Config) Unpin(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	if low == "" {
		return false
	}
	out := make([]string, 0, len(c.Pinned))
	removed := false
	for _, existing := range c.Pinned {
		if strings.ToLower(existing) == low {
			removed = true
			continue
		}
		out = append(out, existing)
	}
	c.Pinned = out
	return removed
}

// FormatTOML renders Config as readable, deterministic TOML.
func FormatTOML(cfg Config) string {
	var sb strings.Builder
	sb.WriteString("# Dew configuration (~/.config/dew/config.toml)\n")
	if len(cfg.Pinned) == 0 {
		sb.WriteString("pinned = []\n")
		return sb.String()
	}
	sb.WriteString("pinned = [\n")
	for _, p := range cfg.Pinned {
		sb.WriteString("  ")
		sb.WriteString(strconv.Quote(p))
		sb.WriteString(",\n")
	}
	sb.WriteString("]\n")
	return sb.String()
}

// ParseTOML parses Dew's TOML config (supporting comments and single/multi-line pinned arrays).
func ParseTOML(raw string) (Config, error) {
	var cfg Config
	lines := strings.Split(raw, "\n")

	inPinnedArray := false
	var arrayBuf strings.Builder

	for idx, line := range lines {
		cleaned := stripTOMLComment(line)
		trimmed := strings.TrimSpace(cleaned)
		if trimmed == "" {
			continue
		}

		if inPinnedArray {
			arrayBuf.WriteString(" ")
			arrayBuf.WriteString(trimmed)
			if strings.Contains(trimmed, "]") {
				inPinnedArray = false
				items, err := parseStringArray(arrayBuf.String())
				if err != nil {
					return cfg, fmt.Errorf("line %d: %w", idx+1, err)
				}
				for _, it := range items {
					cfg.Pin(it)
				}
				arrayBuf.Reset()
			}
			continue
		}

		// Ignore table headers like [dew] for forward compatibility.
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			continue
		}

		eq := strings.IndexByte(trimmed, '=')
		if eq < 0 {
			return cfg, fmt.Errorf("line %d: expected key = value", idx+1)
		}
		key := strings.TrimSpace(trimmed[:eq])
		val := strings.TrimSpace(trimmed[eq+1:])
		if key != "pinned" {
			continue
		}
		if !strings.HasPrefix(val, "[") {
			return cfg, fmt.Errorf("line %d: pinned must be an array", idx+1)
		}
		if strings.Contains(val, "]") {
			items, err := parseStringArray(val)
			if err != nil {
				return cfg, fmt.Errorf("line %d: %w", idx+1, err)
			}
			for _, it := range items {
				cfg.Pin(it)
			}
		} else {
			inPinnedArray = true
			arrayBuf.Reset()
			arrayBuf.WriteString(val)
		}
	}

	if inPinnedArray {
		return cfg, fmt.Errorf("unterminated pinned array")
	}
	return cfg, nil
}

func stripTOMLComment(line string) string {
	inDouble := false
	inSingle := false
	escaped := false
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if escaped {
			escaped = false
			continue
		}
		if ch == '\\' && inDouble {
			escaped = true
			continue
		}
		if ch == '"' && !inSingle {
			inDouble = !inDouble
		} else if ch == '\'' && !inDouble {
			inSingle = !inSingle
		} else if ch == '#' && !inDouble && !inSingle {
			return line[:i]
		}
	}
	return line
}

func parseStringArray(raw string) ([]string, error) {
	open := strings.IndexByte(raw, '[')
	closeIdx := strings.LastIndexByte(raw, ']')
	if open < 0 || closeIdx < open {
		return nil, fmt.Errorf("invalid array syntax %q", raw)
	}
	inner := strings.TrimSpace(raw[open+1 : closeIdx])
	if inner == "" {
		return nil, nil
	}

	var out []string
	i := 0
	for i < len(inner) {
		for i < len(inner) && (inner[i] == ' ' || inner[i] == '\t' || inner[i] == ',') {
			i++
		}
		if i >= len(inner) {
			break
		}
		quote := inner[i]
		if quote != '"' && quote != '\'' {
			return nil, fmt.Errorf("expected quoted string in array at %q", inner[i:])
		}
		start := i
		i++
		escaped := false
		for i < len(inner) {
			if escaped {
				escaped = false
				i++
				continue
			}
			if inner[i] == '\\' && quote == '"' {
				escaped = true
				i++
				continue
			}
			if inner[i] == quote {
				break
			}
			i++
		}
		if i >= len(inner) || inner[i] != quote {
			return nil, fmt.Errorf("unterminated string in array")
		}
		token := inner[start : i+1]
		i++
		if quote == '"' {
			val, err := strconv.Unquote(token)
			if err != nil {
				return nil, fmt.Errorf("invalid string %s: %w", token, err)
			}
			out = append(out, val)
		} else {
			out = append(out, token[1:len(token)-1])
		}
	}
	return out, nil
}
