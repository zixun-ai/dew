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
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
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
	exists := slices.ContainsFunc(c.Pinned, func(s string) bool {
		return strings.EqualFold(s, clean)
	})
	if exists {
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
			if closesArray(trimmed) {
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
		if closesArray(val) {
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

// closesArray reports whether line has a "]" outside quoted strings, so a pinned
// name such as "Foo [beta]" does not end the array early.
func closesArray(line string) bool {
	var inDouble, inSingle bool
	for i := 0; i < len(line); i++ {
		switch ch := line[i]; {
		case ch == '\\' && inDouble:
			i++
		case ch == '"' && !inSingle:
			inDouble = !inDouble
		case ch == '\'' && !inDouble:
			inSingle = !inSingle
		case ch == ']' && !inDouble && !inSingle:
			return true
		}
	}
	return false
}

func stripTOMLComment(line string) string {
	var inDouble, inSingle bool
	for i := 0; i < len(line); i++ {
		switch ch := line[i]; {
		case ch == '\\' && inDouble:
			i++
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
		for i < len(inner) && inner[i] != quote {
			if inner[i] == '\\' && quote == '"' && i+1 < len(inner) {
				i += 2
				continue
			}
			i++
		}
		if i >= len(inner) {
			return nil, fmt.Errorf("unterminated string in array")
		}
		token := inner[start : i+1]
		i++
		if quote == '\'' {
			out = append(out, token[1:len(token)-1])
			continue
		}
		val, err := strconv.Unquote(token)
		if err != nil {
			return nil, fmt.Errorf("invalid string %s: %w", token, err)
		}
		out = append(out, val)
	}
	return out, nil
}
