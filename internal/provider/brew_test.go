package provider

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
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

// tailscaleCask is an auto_updates cask that Homebrew installed at 1.98.5; the
// app has since updated itself, so only its Info.plist knows the real version.
func tailscaleCask(t *testing.T, local appscan.AppBundle) model.Item {
	t.Helper()
	info := []byte(`{"formulae":[],"casks":[{"token":"tailscale-app","name":["Tailscale"],
		"version":"1.106.4","installed":"1.98.5","outdated":true,"auto_updates":true,
		"artifacts":[{"app":["Tailscale.app"]}]}]}`)
	outdated := []byte(`{"formulae":[],"casks":[{"name":"tailscale-app",
		"installed_versions":["1.98.5"],"current_version":"1.106.4","pinned":false}]}`)
	local.Name, local.Path, local.CanonicalPath = "Tailscale", "/Applications/Tailscale.app", "/Applications/Tailscale.app"
	local.BundleID = "io.tailscale.ipn.macsys"
	items, _, err := ParseBrewJSON(info, outdated, []appscan.AppBundle{local})
	if err != nil || len(items) != 1 {
		t.Fatalf("ParseBrewJSON: items=%v err=%v", items, err)
	}
	return items[0]
}

func TestBrewCaskCalibratesToLocalAppVersion(t *testing.T) {
	tests := []struct {
		name, short, build string
		wantCur            string
		wantStatus         model.Status
		wantNote           string
	}{
		{"self-updated to an intermediate version", "1.104.7", "101.104.7", "1.104.7", model.StatusOutdated, "auto_updates"},
		{"self-updated to the latest version", "1.106.4", "101.106.4", "1.106.4", model.StatusUpToDate,
			"auto_updates; updated in-app; brew records 1.98.5"},
		{"self-updated past the cask", "1.107.0", "101.107.0", "1.107.0", model.StatusUpToDate,
			"auto_updates; updated in-app; brew records 1.98.5"},
		{"placeholder Info.plist keeps brew's record", "1.0", "1.0", "1.98.5", model.StatusOutdated, "auto_updates"},
		{"unparsable version keeps brew's record", "beta", "", "1.98.5", model.StatusOutdated, "auto_updates"},
		{"older bundle keeps brew's record", "1.90.0", "", "1.98.5", model.StatusOutdated, "auto_updates"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			it := tailscaleCask(t, appscan.AppBundle{ShortVersion: tc.short, BuildVersion: tc.build})
			if it.CurrentVersion != tc.wantCur || it.Status != tc.wantStatus || it.Note != tc.wantNote {
				t.Fatalf("got current=%q status=%s note=%q, want %q %s %q",
					it.CurrentVersion, it.Status, it.Note, tc.wantCur, tc.wantStatus, tc.wantNote)
			}
			if it.LatestVersion != "1.106.4" {
				t.Fatalf("latest = %q, want 1.106.4", it.LatestVersion)
			}
		})
	}
}

func TestBrewOutdatedFailureMarksUnconfirmedCasks(t *testing.T) {
	info := []byte(`{"formulae":[{"name":"tmux","versions":{"stable":"3.6"},
		"installed":[{"version":"3.6","installed_on_request":true}],"outdated":false}],
		"casks":[
		{"token":"tailscale-app","name":["Tailscale"],"version":"1.106.4","installed":"1.98.5","outdated":false,"auto_updates":true},
		{"token":"iterm2","name":["iTerm2"],"version":"3.6.0","installed":"3.5.0","outdated":true}]}`)
	p := &BrewProvider{
		LookPathFunc: func(string) (string, bool) { return "/opt/homebrew/bin/brew", true },
		RunFunc: func(_ context.Context, _ execx.Options, _ string, args ...string) (execx.Result, error) {
			if args[0] == "info" {
				return execx.Result{Stdout: info}, nil
			}
			return execx.Result{ExitCode: 1}, errors.New("exit status 1")
		},
	}
	res := p.Check(context.Background(), Options{})
	byID := make(map[string]model.Item)
	for _, it := range res.Items {
		byID[it.ID] = it
	}
	if ts := byID["brew-cask:tailscale-app"]; ts.Status != model.StatusError || ts.Error != "update status unknown: brew outdated failed" {
		t.Fatalf("auto_updates cask must not look up to date when brew outdated failed: %+v", ts)
	}
	if it := byID["brew-cask:iterm2"]; it.Status != model.StatusOutdated {
		t.Fatalf("a cask brew info already reports outdated stays outdated: %+v", it)
	}
	if tm := byID["brew-formula:tmux"]; tm.Status != model.StatusUpToDate {
		t.Fatalf("formula status comes from brew info and stays: %+v", tm)
	}
	if len(res.Warnings) == 0 {
		t.Fatal("expected a warning for the failed brew outdated")
	}
}

func TestBrewUpgradeBatchRunsOneCommand(t *testing.T) {
	var gotArgs []string
	var gotOpts execx.Options
	p := &BrewProvider{RunFunc: func(_ context.Context, opts execx.Options, _ string, args ...string) (execx.Result, error) {
		gotArgs, gotOpts = args, opts
		return execx.Result{}, nil
	}}
	items := []model.Item{
		{ID: "brew-cask:iterm2", Name: "iTerm2", Source: model.SourceBrewCask, PackageID: "iterm2"},
		{ID: "brew-cask:zed", Name: "Zed", Source: model.SourceBrewCask, PackageID: "zed"},
	}
	action, err := p.UpgradeBatch(context.Background(), items, false)
	if err != nil || !action.Executed {
		t.Fatalf("UpgradeBatch: %+v, %v", action, err)
	}
	if got := strings.Join(gotArgs, " "); got != "upgrade --cask iterm2 zed" {
		t.Fatalf("args = %q, want one batched cask upgrade", got)
	}
	if !slices.Contains(gotOpts.Env, "HOMEBREW_NO_AUTO_UPDATE=1") {
		t.Fatalf("env %v lacks HOMEBREW_NO_AUTO_UPDATE=1", gotOpts.Env)
	}
	if gotOpts.Stdin != os.Stdin {
		t.Fatal("upgrades must pass the terminal through so sudo can ask for a password")
	}
}
