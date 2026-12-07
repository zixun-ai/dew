package cli

import (
	"context"
	"encoding/json"
	"errors"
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

// exitInterrupted is the conventional shell status for a run stopped by SIGINT.
const exitInterrupted = 130

// interrupted reports whether ctx was canceled (Ctrl-C or SIGTERM). A canceled
// scan holds "context canceled" errors and silently missing updates, so callers
// must not render it as if it were a complete report.
func interrupted(ctx context.Context, stderr io.Writer, cmd string) bool {
	if ctx.Err() == nil {
		return false
	}
	fmt.Fprintf(stderr, "dew %s: interrupted; results were incomplete and are not shown\n", cmd)
	return true
}

func runCheck(ctx context.Context, args []string, configPath string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, `Usage: dew check [flags]

Read-only concurrent scan across Homebrew, Mac App Store (mas), Sparkle
appcasts in /Applications, and curated CLI/app registry rules.

Flags:
  --json                Emit structured JSON report (schema_version: 1, includes dependencies)
  --deps                Expand outdated dependency Homebrew formulae in table output
  --include-prerelease  Include beta/rc/preview versions
  --no-cache            Bypass local caches (~/Library/Caches/dew: HTTP feeds, mas outdated; fresh for 1 hour)

Examples:
  dew check
  dew check --deps
  dew check --json | jq '.summary'
`)
	}

	asJSON := fs.Bool("json", false, "output structured JSON report")
	includePre := fs.Bool("include-prerelease", false, "include prerelease/beta versions")
	noCache := fs.Bool("no-cache", false, "bypass local HTTP and mas caches")
	showDeps := fs.Bool("deps", false, "expand outdated dependency Homebrew formulae")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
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
	if interrupted(ctx, stderr, "check") {
		return exitInterrupted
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
