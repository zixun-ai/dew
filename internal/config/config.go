package config

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type Config struct {
	Pinned []string
}

func DefaultPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".", ".config", "dew", "config.toml")
	}
	return filepath.Join(home, ".config", "dew", "config.toml")
}

func Load(path string) (Config, error) {
	path = cmp.Or(path, DefaultPath())
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return Config{}, nil
		}
		return Config{}, fmt.Errorf("read config %s: %w", path, err)
	}
	return ParseTOML(string(data))
}

func Save(path string, cfg Config) error {
	path = cmp.Or(path, DefaultPath())
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".config-*.toml")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.WriteString(FormatTOML(cfg)); err != nil {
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

func (c Config) PinnedSet() map[string]bool {
	m := make(map[string]bool, len(c.Pinned))
	for _, p := range c.Pinned {
		if k := strings.ToLower(strings.TrimSpace(p)); k != "" {
			m[k] = true
		}
	}
	return m
}

func (c *Config) Pin(name string) bool {
	clean := strings.TrimSpace(name)
	if clean == "" {
		return false
	}
	if slices.ContainsFunc(c.Pinned, func(s string) bool { return strings.EqualFold(s, clean) }) {
		return false
	}
	c.Pinned = append(c.Pinned, clean)
	slices.SortFunc(c.Pinned, func(a, b string) int {
		return cmp.Compare(strings.ToLower(a), strings.ToLower(b))
	})
	return true
}

func (c *Config) Unpin(name string) bool {
	clean := strings.TrimSpace(name)
	if clean == "" {
		return false
	}
	before := len(c.Pinned)
	c.Pinned = slices.DeleteFunc(c.Pinned, func(s string) bool {
		return strings.EqualFold(s, clean)
	})
	return len(c.Pinned) < before
}

func FormatTOML(cfg Config) string {
	var sb strings.Builder
	sb.WriteString("# Dew configuration (~/.config/dew/config.toml)\n")
	if len(cfg.Pinned) == 0 {
		sb.WriteString("pinned = []\n")
		return sb.String()
	}
	sb.WriteString("pinned = [\n")
	for _, p := range cfg.Pinned {
		sb.WriteString("  " + strconv.Quote(p) + ",\n")
	}
	sb.WriteString("]\n")
	return sb.String()
}

func ParseTOML(raw string) (Config, error) {
	var cfg Config
	var arrayBuf strings.Builder
	inPinnedArray := false

	addArray := func(s string, line int) error {
		items, err := parseStringArray(s)
		if err != nil {
			return fmt.Errorf("line %d: %w", line, err)
		}
		for _, it := range items {
			cfg.Pin(it)
		}
		return nil
	}

	for idx, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(stripTOMLComment(line))
		if trimmed == "" {
			continue
		}
		if inPinnedArray {
			arrayBuf.WriteString(" " + trimmed)
			if strings.Contains(trimmed, "]") {
				inPinnedArray = false
				if err := addArray(arrayBuf.String(), idx+1); err != nil {
					return cfg, err
				}
				arrayBuf.Reset()
			}
			continue
		}

		// Ignore table headers like [dew] for forward compatibility.
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			continue
		}

		key, val, ok := strings.Cut(trimmed, "=")
		if !ok {
			return cfg, fmt.Errorf("line %d: expected key = value", idx+1)
		}
		key, val = strings.TrimSpace(key), strings.TrimSpace(val)
		if key != "pinned" {
			continue
		}
		if !strings.HasPrefix(val, "[") {
			return cfg, fmt.Errorf("line %d: pinned must be an array", idx+1)
		}
		if strings.Contains(val, "]") {
			if err := addArray(val, idx+1); err != nil {
				return cfg, err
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
	var inDouble, inSingle, escaped bool
	for i := range len(line) {
		ch := line[i]
		if escaped {
			escaped = false
			continue
		}
		if ch == '\\' && inDouble {
			escaped = true
			continue
		}
		switch {
		case ch == '"' && !inSingle:
			inDouble = !inDouble
		case ch == '\'' && !inDouble:
			inSingle = !inSingle
		case ch == '#' && !inDouble && !inSingle:
			return line[:i]
		}
	}
	return line
}

func parseStringArray(raw string) ([]string, error) {
	open, closeIdx := strings.IndexByte(raw, '['), strings.LastIndexByte(raw, ']')
	if open < 0 || closeIdx < open {
		return nil, fmt.Errorf("invalid array syntax %q", raw)
	}
	inner := strings.TrimSpace(raw[open+1 : closeIdx])
	if inner == "" {
		return nil, nil
	}

	var out []string
	for i := 0; i < len(inner); {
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
