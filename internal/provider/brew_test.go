package provider

import (
	"os"
	"path/filepath"
	"testing"

	"dew/internal/appscan"
	"dew/internal/model"
)

func TestParseBrewJSONFixture(t *testing.T) {
	infoBytes, err := os.ReadFile(filepath.Join("..", "testdata", "brew_info.json"))
	if err != nil {
		t.Fatal(err)
	}
	outBytes, err := os.ReadFile(filepath.Join("..", "testdata", "brew_outdated.json"))
	if err != nil {
		t.Fatal(err)
	}

	apps := []appscan.AppBundle{
		{
			Name:          "CodexBar",
			Path:          "/Applications/CodexBar.app",
			CanonicalPath: "/Applications/CodexBar.app",
			BundleID:      "com.steipete.codexbar",
			ShortVersion:  "0.71.1",
			BuildVersion:  "163",
		},
	}

	items, warnings, err := ParseBrewJSON(infoBytes, outBytes, apps)
	if err != nil {
		t.Fatalf("ParseBrewJSON error: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
	if len(items) != 5 {
		t.Fatalf("len(items) = %d, want 5", len(items))
	}

	byID := make(map[string]model.Item, len(items))
	for _, it := range items {
		byID[it.ID] = it
	}

	cb := byID["brew-cask:codexbar"]
	if cb.Status != model.StatusOutdated || cb.LatestVersion != "0.85.0" {
		t.Fatalf("codexbar unexpected status/ver: %+v", cb)
	}
	if cb.BundleID != "com.steipete.codexbar" || cb.CurrentBuild != "163" {
		t.Fatalf("codexbar did not enrich from local .app: %+v", cb)
	}
	if cb.Note != "auto_updates" {
		t.Fatalf("codexbar note = %q, want auto_updates", cb.Note)
	}

	jq := byID["brew-formula:jq"]
	if jq.Status != model.StatusPinned || !jq.Pinned {
		t.Fatalf("jq should be pinned: %+v", jq)
	}

	ab := byID["brew-formula:abseil"]
	if ab.Status != model.StatusOutdated || ab.Note != "dependency" {
		t.Fatalf("abseil unexpected: %+v", ab)
	}
}
