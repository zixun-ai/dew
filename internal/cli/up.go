package cli

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"dew/internal/execx"
	"dew/internal/model"
	"dew/internal/provider"
)

func runUp(ctx context.Context, args []string, configPath string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("up", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, `Usage: dew up [names...] [flags]

Preview an upgrade plan, confirm, and run safe upgrades. Auto-upgrades only
managed packages (brew, mas, npm global). Standalone /Applications/*.app
bundles are never overwritten; dew opens their official download/release URL.

Flags:
  --all                 Select all outdated, non-pinned items that dew upgrades itself
  --include-manual      With --all, also open download pages for manual items
  --dry-run             Print the upgrade plan without making any changes
  --yes                 Skip the interactive confirmation prompt
  --include-prerelease  Include beta/rc/preview versions when scanning
  --no-cache            Bypass local caches (HTTP feeds, mas outdated)

Examples:
  dew up codexbar opencode --dry-run
  dew up --all --dry-run
  dew up btop --yes
`)
	}

	all := fs.Bool("all", false, "upgrade all outdated items that dew upgrades itself")
	includeManual := fs.Bool("include-manual", false, "with --all, also open download pages for manual items")
	dryRun := fs.Bool("dry-run", false, "preview upgrade plan without executing")
	yes := fs.Bool("yes", false, "skip confirmation prompt")
	includePre := fs.Bool("include-prerelease", false, "include prerelease versions when scanning")
	noCache := fs.Bool("no-cache", false, "bypass local HTTP and mas caches")

	if err := fs.Parse(reorderFlags(args)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	targets := fs.Args()
	if !*all && len(targets) == 0 {
		fmt.Fprintln(stderr, "Usage: dew up [names...] [--all] [--dry-run] [--yes]")
		fmt.Fprintln(stderr, "Specify one or more software names, or pass --all.")
		return 2
	}

	eng, warn := newEngineWithConfig(configPath)
	if warn != "" {
		fmt.Fprintf(stderr, "warn: %s\n", warn)
	}

	report := eng.Check(ctx, *includePre, *noCache)
	if interrupted(ctx, stderr, "up") {
		return exitInterrupted
	}
	pick := selectUpgradeItems(report.Items, targets, *all, *includeManual)

	for _, m := range pick.missing {
		fmt.Fprintf(stderr, "warn: %q not found or already up to date\n", m)
	}
	for _, p := range pick.skippedPinned {
		fmt.Fprintf(stderr, "skip: %s is pinned (run 'dew unpin %s' to unpin)\n", p.Name, p.Name)
	}
	if n := len(pick.skippedManual); n > 0 {
		fmt.Fprintf(stderr, "skip: %d manual item(s) dew cannot upgrade itself "+
			"(pass --include-manual to open their download pages, or name them)\n", n)
	}

	if len(pick.selected) == 0 {
		if len(pick.missing) > 0 && len(pick.skippedPinned) == 0 {
			return 1
		}
		fmt.Fprintln(stdout, "Nothing to upgrade.")
		return 0
	}

	return executeUpgradePlan(ctx, eng, pick.selected, *dryRun, *yes, stdin, stdout, stderr)
}

func executeUpgradePlan(
	ctx context.Context,
	eng *provider.Engine,
	selected []model.Item,
	dryRun, yes bool,
	stdin io.Reader,
	stdout, stderr io.Writer,
) int {
	c := ansi{enabled: isTTY(stdout)}
	steps := planUpgradeSteps(selected)
	printUpgradePlan(stdout, selected, steps, c)

	if dryRun {
		fmt.Fprintf(stdout, "\n%s\n", c.dim("Dry run complete — no changes were made."))
		return 0
	}

	if !yes {
		if stdin == nil {
			stdin = os.Stdin
		}
		fmt.Fprintf(stdout, "\nProceed with %d action(s)? [y/N]: ", len(selected))
		line, err := bufio.NewReader(stdin).ReadString('\n')
		if err != nil && len(line) == 0 {
			fmt.Fprintln(stdout, "Aborted.")
			return 1
		}
		if ans := strings.ToLower(strings.TrimSpace(line)); ans != "y" && ans != "yes" {
			fmt.Fprintln(stdout, "Aborted.")
			return 0
		}
	}

	failures, started := 0, 0
	for _, step := range steps {
		prov := eng.FindProvider(step.source)
		batcher, canBatch := prov.(provider.BatchUpgrader)
		runs := [][]model.Item{step.items}
		if !canBatch || len(step.items) == 1 {
			runs = nil
			for _, it := range step.items {
				runs = append(runs, []model.Item{it})
			}
		}
		for _, items := range runs {
			if ctx.Err() != nil {
				fmt.Fprintf(stderr, "\ndew up: interrupted; %d of %d action(s) not started\n", len(selected)-started, len(selected))
				return exitInterrupted
			}
			started += len(items)
			if prov == nil {
				fmt.Fprintf(stderr, "error: no provider registered for %s (%s)\n", items[0].Name, step.source)
				failures++
				continue
			}

			var action model.UpgradeAction
			var err error
			if len(items) > 1 {
				fmt.Fprintf(stdout, "\n%s %s\n", c.bold("==>"), step.command())
				action, err = batcher.UpgradeBatch(ctx, items, false)
			} else {
				it := items[0]
				fmt.Fprintf(stdout, "\n%s %s (%s → %s)...\n", c.bold("==>"), it.Name, it.CurrentVersion, it.LatestVersion)
				action, err = prov.Upgrade(ctx, it, false)
			}
			if err != nil {
				fmt.Fprintf(stderr, "  %s %v\n", c.red("failed:"), err)
				if errors.Is(err, execx.ErrInterrupted) {
					// Ctrl-C reached only the command that owned the terminal; stop here too.
					fmt.Fprintf(stderr, "\ndew up: interrupted; %d of %d action(s) not started\n", len(selected)-started, len(selected))
					return exitInterrupted
				}
				failures++
				continue
			}
			if action.Message != "" {
				fmt.Fprintf(stdout, "  %s %s\n", c.green("ok:"), action.Message)
			}
		}
	}

	if ctx.Err() != nil {
		fmt.Fprintln(stderr, "\ndew up: interrupted")
		return exitInterrupted
	}
	if failures > 0 {
		fmt.Fprintf(stderr, "\nCompleted with %d failure(s).\n", failures)
		return 1
	}
	fmt.Fprintf(stdout, "\n%s\n", c.green(fmt.Sprintf("Completed %d action(s).", len(selected))))
	return 0
}

func printUpgradePlan(w io.Writer, items []model.Item, steps []upgradeStep, c ansi) {
	fmt.Fprintf(w, "%s\n", c.bold("Upgrade Plan"))

	batched := make(map[string]bool)
	for _, st := range steps {
		if len(st.items) > 1 {
			for _, it := range st.items {
				batched[it.ID] = true
			}
		}
	}

	rows := make([][]string, 0, len(items))
	hasManual := false
	for _, it := range items {
		modeStr := c.green("auto")
		if it.UpgradeMode == model.UpgradeManual {
			modeStr = c.yellow("manual")
			hasManual = true
		}
		action := describePlannedAction(it)
		if batched[it.ID] {
			action = "batched brew upgrade (see Commands)"
		}
		rows = append(rows, []string{it.Name, string(it.Source), formatVersionTransition(it, c), modeStr, action})
	}
	writeTable(w, "  ", []string{"NAME", "SOURCE", "VERSION", "MODE", "ACTION"}, rows, c)

	if len(batched) > 0 {
		fmt.Fprintf(w, "\n%s\n", c.bold("Commands"))
		for i, st := range steps {
			fmt.Fprintf(w, "  %d. %s\n", i+1, st.command())
		}
	}

	if hasManual {
		note := "Safety note: v0.1 never overwrites /Applications/*.app; " +
			"manual items only open official download/release links or print upgrade commands."
		fmt.Fprintf(w, "\n%s\n", c.dim(note))
	}
}

// upgradeStep is one command dew runs: a single item, or every selected brew package
// of one kind, upgraded by one `brew upgrade` call so Homebrew can fetch them in parallel.
type upgradeStep struct {
	source model.Source
	items  []model.Item
}

func planUpgradeSteps(selected []model.Item) []upgradeStep {
	var steps []upgradeStep
	brewStep := make(map[model.Source]int)
	for _, it := range selected {
		if it.Source == model.SourceBrewCask || it.Source == model.SourceBrewFormula {
			if i, ok := brewStep[it.Source]; ok {
				steps[i].items = append(steps[i].items, it)
				continue
			}
			brewStep[it.Source] = len(steps)
		}
		steps = append(steps, upgradeStep{source: it.Source, items: []model.Item{it}})
	}
	return steps
}

func (s upgradeStep) command() string {
	if s.source == model.SourceBrewCask || s.source == model.SourceBrewFormula {
		return "brew " + strings.Join(provider.BrewUpgradeArgs(s.items), " ")
	}
	return describePlannedAction(s.items[0])
}

func describePlannedAction(it model.Item) string {
	switch it.Source {
	case model.SourceBrewCask:
		return "brew upgrade --cask " + cmp.Or(it.PackageID, it.Name)
	case model.SourceBrewFormula:
		return "brew upgrade " + cmp.Or(it.PackageID, it.Name)
	case model.SourceMAS:
		return "mas upgrade " + it.PackageID
	case model.SourceSparkle:
		if u := cmp.Or(it.DownloadURL, it.ReleaseURL); u != "" {
			return "open " + u
		}
		return "update inside app"
	case model.SourceRegistry:
		if it.UpgradeMode == model.UpgradeAuto && it.PackageID != "" {
			return "npm install -g " + it.PackageID + "@latest"
		}
		if it.UpgradeHint != "" {
			return "hint: " + it.UpgradeHint
		}
		if it.ReleaseURL != "" {
			return "open " + it.ReleaseURL
		}
	}
	return "manual"
}

type upgradeSelection struct {
	selected      []model.Item
	skippedPinned []model.Item
	skippedManual []model.Item // --all only: outdated items dew cannot upgrade itself
	missing       []string
}

// selectUpgradeItems picks what to upgrade. --all takes every outdated item dew upgrades
// itself, plus manual ones (download pages) only with includeManual; naming an item
// always selects it.
func selectUpgradeItems(items []model.Item, targets []string, all, includeManual bool) upgradeSelection {
	var pick upgradeSelection
	if all {
		for _, it := range items {
			switch {
			case it.Status == model.StatusPinned:
				pick.skippedPinned = append(pick.skippedPinned, it)
			case it.Status != model.StatusOutdated:
			case it.UpgradeMode == model.UpgradeManual && !includeManual:
				pick.skippedManual = append(pick.skippedManual, it)
			default:
				pick.selected = append(pick.selected, it)
			}
		}
		return pick
	}

	seen := make(map[string]bool)
	for _, raw := range targets {
		q := strings.TrimSpace(raw)
		if q == "" {
			continue
		}
		matched := false
		for _, it := range items {
			if !matchesQuery(it, q) {
				continue
			}
			if it.Status == model.StatusPinned {
				if !seen[it.ID] {
					seen[it.ID] = true
					pick.skippedPinned = append(pick.skippedPinned, it)
				}
				matched = true
			} else if it.Status == model.StatusOutdated {
				if !seen[it.ID] {
					seen[it.ID] = true
					pick.selected = append(pick.selected, it)
				}
				matched = true
			}
		}
		if !matched {
			pick.missing = append(pick.missing, raw)
		}
	}
	return pick
}

func matchesQuery(it model.Item, q string) bool {
	return strings.EqualFold(it.ID, q) || strings.EqualFold(it.Name, q) ||
		strings.EqualFold(it.PackageID, q) || strings.EqualFold(it.BundleID, q)
}

// Move flags before positional args so `dew up codex --dry-run` works with stdlib flag.
// Everything after "--" is positional, as usual.
func reorderFlags(args []string) []string {
	var flags, pos []string
	for i, a := range args {
		if a == "--" {
			flags = append(flags, "--")
			return append(flags, append(pos, args[i+1:]...)...)
		}
		if strings.HasPrefix(a, "-") {
			flags = append(flags, a)
		} else {
			pos = append(pos, a)
		}
	}
	return append(flags, pos...)
}
