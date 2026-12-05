package config

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigRoundTripAndPinUnpin(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dew", "config.toml")

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("load missing config: %v", err)
	}
	if len(cfg.Pinned) != 0 {
		t.Fatalf("expected empty pinned, got %v", cfg.Pinned)
	}

	if !cfg.Pin("codexbar") {
		t.Fatal("expected Pin(codexbar) to return true")
	}
	if cfg.Pin("CodexBar") {
		t.Fatal("expected duplicate case-insensitive Pin to return false")
	}
	cfg.Pin("keka")

	if err := Save(path, cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}

	reloaded, err := Load(path)
	if err != nil {
		t.Fatalf("reload config: %v", err)
	}
	if len(reloaded.Pinned) != 2 || reloaded.Pinned[0] != "codexbar" || reloaded.Pinned[1] != "keka" {
		t.Fatalf("reloaded pinned = %v", reloaded.Pinned)
	}

	if !reloaded.Unpin("KEKA") {
		t.Fatal("expected Unpin(KEKA) to succeed")
	}
	if reloaded.Unpin("missing") {
		t.Fatal("expected Unpin(missing) to return false")
	}
	if err := Save(path, reloaded); err != nil {
		t.Fatalf("save after unpin: %v", err)
	}

	finalCfg, err := Load(path)
	if err != nil {
		t.Fatalf("final load: %v", err)
	}
	if len(finalCfg.Pinned) != 1 || finalCfg.Pinned[0] != "codexbar" {
		t.Fatalf("final pinned = %v", finalCfg.Pinned)
	}
}

func TestParseTOMLVariants(t *testing.T) {
	raw := `
# Comment with "quotes"
pinned = ['Dia', "Codex CLI"] # inline comment
`
	cfg, err := ParseTOML(raw)
	if err != nil {
		t.Fatalf("ParseTOML: %v", err)
	}
	set := cfg.PinnedSet()
	if !set["dia"] || !set["codex cli"] {
		t.Fatalf("unexpected parsed set: %v", set)
	}
}

func TestParseTOMLBracketInsideQuotedName(t *testing.T) {
	raw := "pinned = [\n  \"Foo [beta]\",\n  'bar]',\n  \"baz\",\n]\n"
	cfg, err := ParseTOML(raw)
	if err != nil {
		t.Fatalf("ParseTOML: %v", err)
	}
	if got := strings.Join(cfg.Pinned, "|"); got != "bar]|baz|Foo [beta]" { // pins are kept sorted
		t.Fatalf("pinned = %q, want all three names", got)
	}

	cfg, err = ParseTOML(`pinned = ["a]", "b"]`)
	if err != nil || strings.Join(cfg.Pinned, "|") != "a]|b" {
		t.Fatalf("single-line array: %v, %v", cfg.Pinned, err)
	}

	// FormatTOML output must round-trip.
	back, err := ParseTOML(FormatTOML(Config{Pinned: []string{"x]y", "z"}}))
	if err != nil || strings.Join(back.Pinned, "|") != "x]y|z" {
		t.Fatalf("round trip: %v, %v", back.Pinned, err)
	}
}
