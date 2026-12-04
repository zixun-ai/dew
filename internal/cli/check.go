package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"sync"

	"dew/internal/cache"
	"dew/internal/config"
	"dew/internal/model"
	"dew/internal/provider"
)

func newEngineWithConfig(configPath string) (*provider.Engine, string) {
	httpClient := cache.New("", 0)
	cfg, err := config.Load(configPath)
	warn := ""
	if err != nil {
		warn = fmt.Sprintf("load config: %v", err)
	}
	return &provider.Engine{
		Providers: []provider.Provider{
			provider.NewBrewProvider(),
			provider.NewMASProvider(),
			provider.NewSparkleProvider(httpClient),
			provider.NewRegistryProvider(httpClient),
		},
		Pinned: cfg.PinnedSet(),
	}, warn
}

func runCheck(ctx context.Context, args []string, configPath string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	fs.SetOutput(stderr)

	asJSON := fs.Bool("json", false, "output structured JSON report")
	includePre := fs.Bool("include-prerelease", false, "include prerelease/beta versions")
	noCache := fs.Bool("no-cache", false, "bypass local HTTP ETag cache")
	showDeps := fs.Bool("deps", false, "expand outdated dependency Homebrew formulae")

	if err := fs.Parse(args); err != nil {
		return 2
	}

	eng, warn := newEngineWithConfig(configPath)
	if warn != "" && !*asJSON {
		fmt.Fprintf(stderr, "warn: %s\n", warn)
	}

	tty := isTTY(stdout)
	var prog *progressWriter
	if !*asJSON && tty {
		prog = newProgressWriter(stderr, len(eng.Providers))
		eng.OnProgress = prog.Update
	}
	report := eng.Check(ctx, *includePre, *noCache)
	if prog != nil {
		prog.Clear()
	}

	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			fmt.Fprintf(stderr, "dew check: encode json: %v\n", err)
			return 1
		}
		return 0
	}

	renderCheckReport(stdout, report, tty, *showDeps)
	return 0
}

type progressWriter struct {
	mu    sync.Mutex
	w     io.Writer
	total int
}

func newProgressWriter(w io.Writer, total int) *progressWriter {
	p := &progressWriter{w: w, total: total}
	fmt.Fprintf(w, "\r\x1b[KScanning (0/%d)...", total)
	return p
}

func (p *progressWriter) Update(done, total int, src model.Source) {
	p.mu.Lock()
	defer p.mu.Unlock()
	fmt.Fprintf(p.w, "\r\x1b[KScanning (%d/%d) — %s...", done, total, src)
}

func (p *progressWriter) Clear() {
	p.mu.Lock()
	defer p.mu.Unlock()
	fmt.Fprint(p.w, "\r\x1b[K")
}
