package provider

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"dew/internal/appscan"
	"dew/internal/execx"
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

func TestParseBrewJSONDowngradeNotMarkedOutdated(t *testing.T) {
	infoRaw := []byte(`{
		"formulae": [
			{
				"name": "netpbm",
				"versions": {"stable": "10.86.51"},
				"installed": [{"version": "11.02.30", "installed_on_request": false}],
				"pinned": false,
				"outdated": true
			},
			{
				"name": "openssl@3",
				"versions": {"stable": "3.5.10"},
				"installed": [{"version": "3.6.3", "installed_on_request": false}],
				"pinned": false,
				"outdated": true
			},
			{
				"name": "icu4c@78",
				"versions": {"stable": "78.3_1"},
				"installed": [{"version": "78.3", "installed_on_request": false}],
				"pinned": false,
				"outdated": true
			}
		],
		"casks": [
			{
				"token": "demo-downgrade",
				"name": ["Demo"],
				"version": "1.0.0",
				"installed": "2.0.0",
				"outdated": true,
				"artifacts": []
			}
		]
	}`)
	outdatedRaw := []byte(`{
		"formulae": [
			{"name": "netpbm", "installed_versions": ["11.02.30"], "current_version": "10.86.51", "pinned": false},
			{"name": "openssl@3", "installed_versions": ["3.6.3"], "current_version": "3.5.10", "pinned": false},
			{"name": "icu4c@78", "installed_versions": ["78.3"], "current_version": "78.3_1", "pinned": false}
		],
		"casks": [
			{"name": "demo-downgrade", "installed_versions": ["2.0.0"], "current_version": "1.0.0", "pinned": false}
		]
	}`)

	items, warnings, err := ParseBrewJSON(infoRaw, outdatedRaw, nil)
	if err != nil || len(warnings) != 0 {
		t.Fatalf("err=%v warnings=%v", err, warnings)
	}
	byID := map[string]model.Item{}
	for _, it := range items {
		byID[it.ID] = it
	}

	for _, id := range []string{"brew-formula:netpbm", "brew-formula:openssl@3", "brew-cask:demo-downgrade"} {
		it := byID[id]
		if it.Status == model.StatusOutdated {
			t.Errorf("%s (%s -> %s) must not be marked outdated", id, it.CurrentVersion, it.LatestVersion)
		}
		if it.Note == "" {
			t.Errorf("%s expected explanatory note when brew reports non-newer version", id)
		}
	}

	icu := byID["brew-formula:icu4c@78"]
	if icu.Status != model.StatusOutdated {
		t.Errorf("icu4c@78 (78.3 -> 78.3_1) must stay outdated, got %+v", icu)
	}
}

func TestBrewProviderSkipsWhenCLIMissing(t *testing.T) {
	ran := false
	p := &BrewProvider{
		LookPathFunc: func(string) (string, bool) { return "", false },
		RunFunc: func(context.Context, execx.Options, string, ...string) (execx.Result, error) {
			ran = true
			return execx.Result{}, nil
		},
	}
	res := p.Check(context.Background(), Options{})
	if res.Available || res.Skipped == "" || ran {
		t.Fatalf("expected clean skip when brew missing: avail=%v skipped=%q ran=%v", res.Available, res.Skipped, ran)
	}
}
