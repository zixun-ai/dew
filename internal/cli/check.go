package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"

	"dew/internal/cache"
	"dew/internal/config"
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

	if err := fs.Parse(args); err != nil {
		return 2
	}

	eng, warn := newEngineWithConfig(configPath)
	if warn != "" && !*asJSON {
		fmt.Fprintf(stderr, "warn: %s\n", warn)
	}
	report := eng.Check(ctx, *includePre, *noCache)

	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			fmt.Fprintf(stderr, "dew check: encode json: %v\n", err)
			return 1
		}
		return 0
	}

	renderCheckReport(stdout, report, isTTY(stdout))
	return 0
}
