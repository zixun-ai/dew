package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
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

	brewCalls := 0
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
			{
				ID:       "google-chrome",
				Name:     "Google Chrome",
				BundleID: "com.google.Chrome",
				Upstream: "brew_cask",
				Package:  "google-chrome",
			},
			{
				ID:           "microsoft-word",
				Name:         "Microsoft Word",
				BundleID:     "com.microsoft.Word",
				VersionField: "build",
				Upstream:     "brew_cask",
				Package:      "microsoft-word",
			},
		},
		LookPathFunc: func(bin string) (string, bool) {
			if bin == "brew" {
				return "/opt/homebrew/bin/brew", true
			}
			return "", false
		},
		RunFunc: func(ctx context.Context, opts execx.Options, name string, args ...string) (execx.Result, error) {
			brewCalls++
			return execx.Result{Stdout: []byte(`{"casks":[
				{"token":"google-chrome","version":"158.0.8127.108","homepage":"https://www.google.com/chrome/"},
				{"token":"microsoft-word","version":"16.115.26112915","homepage":"https://www.microsoft.com/word"}
			]}`)}, nil
		},
	}

	res := p.Check(context.Background(), Options{
		Apps: []appscan.AppBundle{
			{Name: "QGIS", Path: "/Applications/QGIS.app", BundleID: "org.qgis.qgis3", ShortVersion: "3.44.15"},
			{Name: "Google Chrome", Path: "/Applications/Google Chrome.app", BundleID: "com.google.Chrome", ShortVersion: "158.0.8127.37"},
			{Name: "Microsoft Word", Path: "/Applications/Microsoft Word.app", BundleID: "com.microsoft.Word", ShortVersion: "16.115.3", BuildVersion: "16.115.26112915"},
		},
	})
	if brewCalls != 1 {
		t.Fatalf("expected 1 batched brew call, got %d", brewCalls)
	}
	if len(res.Items) != 3 {
		t.Fatalf("len(items) = %d, want 3", len(res.Items))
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
}
