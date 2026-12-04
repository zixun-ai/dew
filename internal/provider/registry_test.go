package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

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
