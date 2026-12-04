package provider

import (
	"testing"

	"dew/internal/model"
)

func TestDeduplicateCrossSource(t *testing.T) {
	items := []model.Item{
		// Same app from brew-cask and sparkle (matched by BundleID)
		{
			ID:             "sparkle:com.steipete.codexbar",
			Name:           "CodexBar",
			Source:         model.SourceSparkle,
			BundleID:       "com.steipete.codexbar",
			AppPath:        "/Applications/CodexBar.app",
			CurrentVersion: "0.71.1",
			LatestVersion:  "0.86.0",
			Status:         model.StatusOutdated,
			UpgradeMode:    model.UpgradeManual,
			DownloadURL:    "https://example.com/codexbar.dmg",
		},
		{
			ID:             "brew-cask:codexbar",
			Name:           "CodexBar",
			Source:         model.SourceBrewCask,
			PackageID:      "codexbar",
			BundleID:       "com.steipete.codexbar",
			AppPath:        "/Applications/CodexBar.app",
			CurrentVersion: "0.71.1",
			LatestVersion:  "0.85.0",
			Status:         model.StatusOutdated,
			UpgradeMode:    model.UpgradeAuto,
			Note:           "auto_updates",
		},
		// Same app from MAS and brew-cask (matched by AppPath; MAS wins)
		{
			ID:             "brew-cask:keka",
			Name:           "Keka",
			Source:         model.SourceBrewCask,
			PackageID:      "keka",
			AppPath:        "/Applications/Keka.app",
			CurrentVersion: "1.6.8",
			LatestVersion:  "1.6.9",
			Status:         model.StatusOutdated,
			UpgradeMode:    model.UpgradeAuto,
		},
		{
			ID:             "mas:470158793",
			Name:           "Keka",
			Source:         model.SourceMAS,
			PackageID:      "470158793",
			AppPath:        "/Applications/Keka.app",
			CurrentVersion: "1.6.8",
			LatestVersion:  "1.6.9",
			Status:         model.StatusOutdated,
			UpgradeMode:    model.UpgradeAuto,
		},
		// Same CLI from brew-formula and registry (gh installed via Homebrew)
		{
			ID:             "brew-formula:gh",
			Name:           "gh",
			Source:         model.SourceBrewFormula,
			PackageID:      "gh",
			CurrentVersion: "2.95.0",
			LatestVersion:  "2.106.0",
			Status:         model.StatusOutdated,
			UpgradeMode:    model.UpgradeAuto,
		},
		{
			ID:             "registry:gh",
			Name:           "GitHub CLI",
			Source:         model.SourceRegistry,
			PackageID:      "gh",
			BinaryPath:     "/opt/homebrew/Cellar/gh/2.95.0/bin/gh",
			CurrentVersion: "2.95.0",
			LatestVersion:  "2.106.0",
			Status:         model.StatusOutdated,
			UpgradeMode:    model.UpgradeManual,
		},
		// Distinct app only in Sparkle (must remain untouched)
		{
			ID:             "sparkle:com.tw93.MoleApp",
			Name:           "Mole",
			Source:         model.SourceSparkle,
			BundleID:       "com.tw93.MoleApp",
			AppPath:        "/Applications/Mole.app",
			CurrentVersion: "1.12.1",
			LatestVersion:  "1.13.0",
			Status:         model.StatusOutdated,
			UpgradeMode:    model.UpgradeManual,
		},
	}

	got := Deduplicate(items)
	if len(got) != 4 {
		t.Fatalf("len(deduped) = %d, want 4: %+v", len(got), got)
	}

	byID := map[string]model.Item{}
	for _, it := range got {
		byID[it.ID] = it
	}

	cb, ok := byID["brew-cask:codexbar"]
	if !ok {
		t.Fatal("expected brew-cask:codexbar to win over sparkle")
	}
	if len(cb.SecondarySources) != 1 || cb.SecondarySources[0] != model.SourceSparkle {
		t.Fatalf("codexbar secondary sources = %v, want [sparkle]", cb.SecondarySources)
	}

	keka, ok := byID["mas:470158793"]
	if !ok {
		t.Fatal("expected mas:470158793 to win over brew-cask")
	}
	if len(keka.SecondarySources) != 1 || keka.SecondarySources[0] != model.SourceBrewCask {
		t.Fatalf("keka secondary sources = %v, want [brew-cask]", keka.SecondarySources)
	}

	gh, ok := byID["brew-formula:gh"]
	if !ok {
		t.Fatal("expected brew-formula:gh to win over registry:gh")
	}
	if len(gh.SecondarySources) != 1 || gh.SecondarySources[0] != model.SourceRegistry {
		t.Fatalf("gh secondary sources = %v, want [registry]", gh.SecondarySources)
	}

	if _, ok := byID["sparkle:com.tw93.MoleApp"]; !ok {
		t.Fatal("expected sparkle:com.tw93.MoleApp to be preserved")
	}
}

func TestDeduplicateDoesNotMergeNonHomebrewNPMCLI(t *testing.T) {
	items := []model.Item{
		{
			ID:             "brew-formula:codex",
			Name:           "codex",
			Source:         model.SourceBrewFormula,
			PackageID:      "codex",
			CurrentVersion: "0.1.0",
			LatestVersion:  "0.2.0",
			Status:         model.StatusOutdated,
		},
		{
			ID:             "registry:codex",
			Name:           "Codex CLI",
			Source:         model.SourceRegistry,
			PackageID:      "@openai/codex",
			BinaryPath:     "/Users/test/.nvm/versions/node/v24/lib/node_modules/@openai/codex/bin/codex",
			CurrentVersion: "0.167.0",
			LatestVersion:  "0.174.0",
			Status:         model.StatusOutdated,
		},
	}
	got := Deduplicate(items)
	if len(got) != 2 {
		t.Fatalf("non-Homebrew npm CLI must not merge into brew-formula: got %d items (%+v)", len(got), got)
	}
}
