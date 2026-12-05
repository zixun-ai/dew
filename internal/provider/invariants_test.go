package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"dew/internal/appscan"
	"dew/internal/cache"
	"dew/internal/execx"
	"dew/internal/model"
)

type recordedCmd struct {
	name    string
	args    []string
	env     []string
	timeout time.Duration
}

type cmdRecorder struct {
	mu    sync.Mutex
	calls []recordedCmd
	reply func(name string, args []string) execx.Result
}

func (r *cmdRecorder) run(_ context.Context, opts execx.Options, name string, args ...string) (execx.Result, error) {
	r.mu.Lock()
	r.calls = append(r.calls, recordedCmd{name: name, args: slices.Clone(args), env: slices.Clone(opts.Env), timeout: opts.Timeout})
	r.mu.Unlock()
	if opts.Timeout <= 0 {
		return execx.Result{}, execx.ErrNoTimeout
	}
	if r.reply != nil {
		return r.reply(name, args), nil
	}
	return execx.Result{}, nil
}

// readOnlySubcommands are the only package-manager subcommands `dew check` and
// `dew doctor` may run: they must never install, upgrade, or `brew update`.
var readOnlySubcommands = map[string][]string{
	"brew": {"info", "outdated", "list", "config", "--version", "--prefix"},
	"mas":  {"list", "outdated", "version"},
}

var homebrewEnv = []string{"HOMEBREW_NO_AUTO_UPDATE=1", "HOMEBREW_NO_ENV_HINTS=1", "HOMEBREW_NO_ANALYTICS=1"}

func assertReadOnly(t *testing.T, calls []recordedCmd) {
	t.Helper()
	for _, c := range calls {
		base := filepath.Base(c.name)
		line := strings.TrimSpace(c.name + " " + strings.Join(c.args, " "))
		if c.timeout <= 0 {
			t.Errorf("%q runs without a timeout", line)
		}
		switch base {
		case "open", "npm", "pnpm", "bun", "yarn", "sudo", "softwareupdate", "installer":
			t.Errorf("check ran %q: checks are read-only", line)
		case "brew", "mas":
			if len(c.args) == 0 || !slices.Contains(readOnlySubcommands[base], c.args[0]) {
				t.Errorf("check ran %q: only %v are read-only", line, readOnlySubcommands[base])
			}
		}
		if base == "brew" {
			for _, kv := range homebrewEnv {
				if !slices.Contains(c.env, kv) {
					t.Errorf("%q runs without %s", line, kv)
				}
			}
		}
	}
}

func TestChecksRunOnlyReadOnlyCommands(t *testing.T) {
	ctx := context.Background()
	found := func(string) (string, bool) { return "/opt/homebrew/bin/x", true }

	brewRec := &cmdRecorder{reply: func(string, []string) execx.Result {
		return execx.Result{Stdout: []byte(`{"formulae":[],"casks":[]}`)}
	}}
	brew := &BrewProvider{LookPathFunc: found, RunFunc: brewRec.run}
	brew.Check(ctx, Options{})
	_, _ = brew.InstalledCasks(ctx, nil)

	masRec := &cmdRecorder{reply: func(_ string, args []string) execx.Result {
		if args[0] == "list" {
			return execx.Result{Stdout: []byte("682658836  GarageBand  (10.4.12)\n")}
		}
		return execx.Result{}
	}}
	(&MASProvider{CacheDir: t.TempDir(), LookPathFunc: found, RunFunc: masRec.run}).Check(ctx, Options{NoCache: true})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"latest":"2.0.0","tag_name":"v2.0.0"}`))
	}))
	defer srv.Close()
	regRec := &cmdRecorder{reply: func(string, []string) execx.Result {
		return execx.Result{Stdout: []byte("tool 1.0.0\n")}
	}}
	reg := &RegistryProvider{
		Client: cache.New(t.TempDir(), 5*time.Second), NPMBaseURL: srv.URL, GitHubAPIURL: srv.URL,
		Rules: []RegistryRule{
			{ID: "a", Name: "A", Binary: "a", VersionArgs: []string{"--version"},
				VersionRegex: `([0-9.]+)`, Upstream: "npm", Package: "a"},
			{ID: "b", Name: "B", Binary: "b", VersionArgs: []string{"--version"},
				VersionRegex: `([0-9.]+)`, Upstream: "github_release", Repo: "o/b"},
		},
		LookPathFunc:    func(bin string) (string, bool) { return "/usr/local/bin/" + bin, true },
		LoadCatalogFunc: func() CaskCatalog { return CaskCatalog{} },
		RunFunc:         regRec.run,
	}
	reg.Check(ctx, Options{NoCache: true})

	for name, rec := range map[string]*cmdRecorder{"brew": brewRec, "mas": masRec, "registry": regRec} {
		if len(rec.calls) == 0 {
			t.Errorf("%s: recorder saw no commands; the test no longer exercises Check", name)
		}
		assertReadOnly(t, rec.calls)
	}
}

// Sparkle and GitHub-release apps are never replaced by Dew in v0.1: upgrading
// one may only open its official http(s) download or release page.
func TestManualSourcesOnlyOpenOfficialURLs(t *testing.T) {
	ctx := context.Background()
	rec := &cmdRecorder{}
	sparkleItem := model.Item{ID: "sparkle:x", Name: "X", Source: model.SourceSparkle,
		AppPath: "/Applications/X.app", DownloadURL: "https://example.com/X.zip", UpgradeMode: model.UpgradeManual}
	if _, err := (&SparkleProvider{RunFunc: rec.run}).Upgrade(ctx, sparkleItem, false); err != nil {
		t.Fatal(err)
	}
	ghItem := model.Item{ID: "registry:y", Name: "Y", Source: model.SourceRegistry,
		ReleaseURL: "https://github.com/o/y/releases/tag/v2", UpgradeMode: model.UpgradeManual}
	if _, err := (&RegistryProvider{RunFunc: rec.run}).Upgrade(ctx, ghItem, false); err != nil {
		t.Fatal(err)
	}
	if len(rec.calls) != 2 {
		t.Fatalf("calls = %+v, want one `open` per item", rec.calls)
	}
	for _, c := range rec.calls {
		if c.name != "open" || len(c.args) != 1 || !strings.HasPrefix(c.args[0], "https://") {
			t.Errorf("manual upgrade ran %s %v: it may only open an https URL", c.name, c.args)
		}
	}
}

// One installed app yields one item, from the most authoritative source.
func TestDeduplicateAuthorityOrder(t *testing.T) {
	order := []model.Source{model.SourceMAS, model.SourceBrewCask, model.SourceBrewFormula,
		model.SourceSparkle, model.SourceRegistry}
	app := appscan.AppBundle{Path: "/Applications/Same.app"}
	for i := range order {
		var items []model.Item
		for j := len(order) - 1; j >= i; j-- {
			items = append(items, model.Item{ID: string(order[j]) + ":same", Name: "Same", Source: order[j],
				BundleID: "com.example.same", AppPath: app.Path, PackageID: "same"})
		}
		got := Deduplicate(items)
		if len(got) != 1 || got[0].Source != order[i] {
			t.Errorf("sources %v: got %d item(s), first from %v; want one item from %s",
				order[i:], len(got), sourcesOf(got), order[i])
		}
	}
}

func sourcesOf(items []model.Item) []model.Source {
	out := make([]model.Source, len(items))
	for i, it := range items {
		out[i] = it.Source
	}
	return out
}
