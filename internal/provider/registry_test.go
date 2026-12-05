package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"dew/internal/appscan"
	"dew/internal/cache"
	"dew/internal/execx"
	"dew/internal/model"
)

func TestRegistryProviderNPMAndGitHub(t *testing.T) {
	npmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"latest":"0.170.0","beta":"0.171.0-beta.1"}`))
	}))
	defer npmSrv.Close()

	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"tag_name":"v1.2.0","html_url":"https://github.com/example/tool/releases/tag/v1.2.0"}`))
	}))
	defer ghSrv.Close()

	p := &RegistryProvider{
		Client:       cache.New(t.TempDir(), 5*time.Second),
		NPMBaseURL:   npmSrv.URL,
		GitHubAPIURL: ghSrv.URL,
		Rules: []RegistryRule{
			{
				ID:           "codex",
				Name:         "Codex CLI",
				Binary:       "codex",
				VersionArgs:  []string{"--version"},
				VersionRegex: `([0-9]+\.[0-9]+\.[0-9]+)`,
				Upstream:     "npm",
				Package:      "@openai/codex",
			},
			{
				ID:           "goose",
				Name:         "Goose",
				Binary:       "goose",
				VersionArgs:  []string{"--version"},
				VersionRegex: `([0-9]+\.[0-9]+\.[0-9]+)`,
				Upstream:     "github_release",
				Repo:         "block/goose",
			},
		},
		LookPathFunc: func(bin string) (string, bool) {
			switch bin {
			case "codex":
				return "/Users/test/.nvm/versions/node/v24/lib/node_modules/@openai/codex/bin/codex.js", true
			case "goose":
				return "/usr/local/bin/goose", true
			default:
				return "", false
			}
		},
		RunFunc: func(ctx context.Context, opts execx.Options, name string, args ...string) (execx.Result, error) {
			if name == "/usr/local/bin/goose" {
				return execx.Result{Stdout: []byte("goose 1.2.0\n")}, nil
			}
			return execx.Result{Stdout: []byte("codex-cli 0.167.0\n")}, nil
		},
	}

	res := p.Check(context.Background(), Options{})
	if len(res.Items) != 2 {
		t.Fatalf("len(items) = %d, want 2", len(res.Items))
	}
	byID := map[string]model.Item{}
	for _, it := range res.Items {
		byID[it.ID] = it
	}

	codex := byID["registry:codex"]
	if codex.Status != model.StatusOutdated || codex.LatestVersion != "0.170.0" || codex.UpgradeMode != model.UpgradeAuto {
		t.Fatalf("unexpected codex item: %+v", codex)
	}
	goose := byID["registry:goose"]
	if goose.Status != model.StatusUpToDate || goose.UpgradeMode != model.UpgradeManual {
		t.Fatalf("unexpected goose item: %+v", goose)
	}
}

func TestRegistryProviderAppBundleGitHubAndBrewCatalog(t *testing.T) {
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"tag_name":"final-3_44_16","html_url":"https://github.com/qgis/QGIS/releases/tag/final-3_44_16"}`))
	}))
	defer ghSrv.Close()

	runCalled := false
	cat := loadFixtureCatalog(t)
	p := &RegistryProvider{
		Client:       cache.New(t.TempDir(), 5*time.Second),
		GitHubAPIURL: ghSrv.URL,
		Rules: []RegistryRule{
			{
				ID:           "qgis",
				Name:         "QGIS",
				BundleID:     "org.qgis.qgis3",
				VersionRegex: `final-([0-9]+_[0-9]+_[0-9]+)`,
				Upstream:     "github_release",
				Repo:         "qgis/QGIS",
			},
		},
		LoadCatalogFunc: func() CaskCatalog { return cat },
		LookPathFunc:    func(string) (string, bool) { return "", false },
		RunFunc: func(ctx context.Context, opts execx.Options, name string, args ...string) (execx.Result, error) {
			runCalled = true
			return execx.Result{}, nil
		},
	}

	res := p.Check(context.Background(), Options{
		Apps: []appscan.AppBundle{
			{Name: "QGIS", Path: "/Applications/QGIS.app", BundleID: "org.qgis.qgis3", ShortVersion: "3.44.15"},
			{Name: "Google Chrome", Path: "/Applications/Google Chrome.app", BundleID: "com.google.Chrome", ShortVersion: "158.0.8127.37"},
			{Name: "Microsoft Word", Path: "/Applications/Microsoft Word.app", BundleID: "com.microsoft.Word", ShortVersion: "16.115.3", BuildVersion: "16.115.26112915"},
			{Name: "Gemini", Path: "/Applications/Gemini.app", BundleID: "com.google.GeminiMacOS", ShortVersion: "1.150.3.1601"},
		},
	})
	if runCalled {
		t.Fatal("generic cask catalog matching must not spawn any subprocess")
	}
	if len(res.Items) != 4 {
		t.Fatalf("len(items) = %d, want 4", len(res.Items))
	}
	byID := map[string]model.Item{}
	for _, it := range res.Items {
		byID[it.ID] = it
	}
	if q := byID["registry:qgis"]; q.Status != model.StatusOutdated || q.LatestVersion != "3.44.16" || q.UpgradeMode != model.UpgradeManual {
		t.Fatalf("unexpected qgis: %+v", q)
	}
	if ch := byID["registry:google-chrome"]; ch.Status != model.StatusOutdated || ch.LatestVersion != "158.0.8127.108" || ch.UpgradeMode != model.UpgradeManual {
		t.Fatalf("unexpected chrome: %+v", ch)
	}
	if mw := byID["registry:microsoft-word"]; mw.Status != model.StatusUpToDate {
		t.Fatalf("unexpected word (build version should match up_to_date): %+v", mw)
	}
	if gem := byID["registry:google-gemini"]; gem.Status != model.StatusUpToDate || gem.PackageID != "google-gemini" {
		t.Fatalf("unexpected gemini: %+v", gem)
	}
}

func TestBuildCatalogAppItemStaleCaskNote(t *testing.T) {
	cases := []struct {
		name string
		app  appscan.AppBundle
		cask CatalogCask
		want string
	}{
		{
			name: "Antigravity newer than cask",
			app:  appscan.AppBundle{Name: "Antigravity", BundleID: "com.google.antigravity", ShortVersion: "2.38.0"},
			cask: CatalogCask{Token: "antigravity", Version: "2.37.0,6712985268387840"},
			want: "cask catalog has 2.37.0 (not newer)",
		},
		{
			name: "Microsoft Outlook build newer than cask",
			app:  appscan.AppBundle{Name: "Microsoft Outlook", BundleID: "com.microsoft.Outlook", ShortVersion: "16.115.3", BuildVersion: "16.115.26112915"},
			cask: CatalogCask{Token: "microsoft-outlook", Version: "16.115.26110837"},
			want: "cask catalog has 16.115.26110837 (not newer)",
		},
		{
			name: "QQMusic newer than cask",
			app:  appscan.AppBundle{Name: "QQMusic", BundleID: "com.tencent.QQMusicMac", ShortVersion: "11.11.1"},
			cask: CatalogCask{Token: "qqmusic", Version: "11.11.0,01,hash"},
			want: "cask catalog has 11.11.0 (not newer)",
		},
		{
			name: "Incomparable version format stays up_to_date with note",
			app:  appscan.AppBundle{Name: "OneDrive", BundleID: "com.microsoft.OneDrive", ShortVersion: "26.213.1101", BuildVersion: "999"},
			cask: CatalogCask{Token: "onedrive", Version: "26.213.1101.0008"},
			want: "cannot compare reliably",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			it, ok := buildCatalogAppItem(tc.app, tc.cask, false)
			if !ok {
				t.Fatal("expected item")
			}
			if it.Status != model.StatusUpToDate {
				t.Fatalf("status = %s, want up_to_date", it.Status)
			}
			if !strings.Contains(it.Note, tc.want) {
				t.Fatalf("note = %q, want substring %q", it.Note, tc.want)
			}
		})
	}
}

func TestGlobalCLIOwnerDecidesUpgradeMode(t *testing.T) {
	tests := []struct {
		path, wantOwner, wantHint string
		wantNPMAuto               bool
	}{
		{"/opt/homebrew/lib/node_modules/opencode-ai/bin/opencode", "npm", "", true},
		{"/Users/me/.nvm/versions/node/v24.1.0/lib/node_modules/opencode-ai/bin/opencode", "npm", "", true},
		{"/Users/me/Library/pnpm/global/5/node_modules/.pnpm/opencode-ai@1.2.0/node_modules/opencode-ai/bin/opencode",
			"pnpm", "pnpm add -g opencode-ai@latest", false},
		{"/Users/me/.bun/install/global/node_modules/opencode-ai/bin/opencode",
			"bun", "bun add -g opencode-ai@latest", false},
		{"/Users/me/.config/yarn/global/node_modules/opencode-ai/bin/opencode",
			"yarn", "yarn global add opencode-ai@latest", false},
	}
	for _, tc := range tests {
		if got := isNPMManagedBinary(tc.path, "opencode-ai"); got != tc.wantNPMAuto {
			t.Errorf("isNPMManagedBinary(%s) = %v, want %v", tc.path, got, tc.wantNPMAuto)
		}
		owner, hint := globalCLIOwner(tc.path, "opencode-ai")
		if owner != tc.wantOwner || hint != tc.wantHint {
			t.Errorf("globalCLIOwner(%s) = %q, %q; want %q, %q", tc.path, owner, hint, tc.wantOwner, tc.wantHint)
		}
	}
}
