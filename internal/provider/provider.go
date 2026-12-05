package provider

import (
	"cmp"
	"context"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"dew/internal/appscan"
	"dew/internal/execx"
	"dew/internal/model"
)

type Options struct {
	IncludePrerelease bool
	NoCache           bool
	Apps              []appscan.AppBundle
	MacOSVersion      string
	Arch              string
}

type Result struct {
	Source    model.Source
	Available bool
	Skipped   string
	Duration  time.Duration
	Items     []model.Item
	Warnings  []string
}

type Provider interface {
	Name() model.Source
	Check(ctx context.Context, opts Options) Result
	Upgrade(ctx context.Context, item model.Item, dryRun bool) (model.UpgradeAction, error)
}

// BatchUpgrader is implemented by providers that upgrade several items of one source
// with a single command (e.g. one `brew upgrade --cask a b c`).
type BatchUpgrader interface {
	UpgradeBatch(ctx context.Context, items []model.Item, dryRun bool) (model.UpgradeAction, error)
}

type Engine struct {
	Providers  []Provider
	AppDirs    []string
	Pinned     map[string]bool
	OnProgress func(done, total int, src model.Source)
}

var (
	sourceOrder = map[model.Source]int{
		model.SourceMAS: 1, model.SourceBrewCask: 2, model.SourceSparkle: 3,
		model.SourceRegistry: 4, model.SourceBrewFormula: 5,
	}
	statusOrder = map[model.Status]int{
		model.StatusOutdated: 1, model.StatusPinned: 2, model.StatusError: 3, model.StatusUpToDate: 4,
	}
)

func (e *Engine) Check(ctx context.Context, includePrerelease, noCache bool) model.CheckReport {
	dirs := e.AppDirs
	if len(dirs) == 0 {
		dirs = appscan.DefaultDirs()
	}

	opts := Options{
		IncludePrerelease: includePrerelease,
		NoCache:           noCache,
		Apps:              appscan.Scan(dirs),
		MacOSVersion:      detectMacOSVersion(ctx),
		Arch:              runtime.GOARCH,
	}

	results := make([]Result, len(e.Providers))
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		done int
	)
	total := len(e.Providers)
	for i, p := range e.Providers {
		wg.Add(1)
		go func(idx int, prov Provider) {
			defer wg.Done()
			start := time.Now()
			res := prov.Check(ctx, opts)
			res.Source = cmp.Or(res.Source, prov.Name())
			res.Duration = cmp.Or(res.Duration, time.Since(start))
			results[idx] = res
			if e.OnProgress != nil {
				mu.Lock()
				done++
				d := done
				mu.Unlock()
				e.OnProgress(d, total, res.Source)
			}
		}(i, p)
	}
	wg.Wait()

	var allItems []model.Item
	diags := make([]model.ProviderDiag, 0, len(results))
	for _, r := range results {
		diags = append(diags, model.ProviderDiag{
			Source:     r.Source,
			Available:  r.Available,
			Skipped:    r.Skipped,
			DurationMS: r.Duration.Milliseconds(),
			Warnings:   r.Warnings,
		})
		allItems = append(allItems, r.Items...)
	}

	deduped := Deduplicate(allItems)
	applyPins(deduped, e.Pinned)
	sortItems(deduped)

	return model.CheckReport{
		SchemaVersion: model.SchemaVersion,
		GeneratedAt:   time.Now().UTC(),
		Summary:       computeSummary(deduped),
		Items:         deduped,
		Providers:     diags,
	}
}

func (e *Engine) FindProvider(src model.Source) Provider {
	for _, p := range e.Providers {
		if p.Name() == src {
			return p
		}
		// BrewProvider handles both brew-cask and brew-formula.
		if _, ok := p.(*BrewProvider); ok && (src == model.SourceBrewCask || src == model.SourceBrewFormula) {
			return p
		}
	}
	return nil
}

func applyPins(items []model.Item, pinned map[string]bool) {
	if len(pinned) == 0 {
		return
	}
	for i := range items {
		if isPinned(items[i], pinned) {
			items[i].Pinned = true
			if items[i].Status == model.StatusOutdated {
				items[i].Status = model.StatusPinned
			}
		}
	}
}

func isPinned(it model.Item, pinned map[string]bool) bool {
	for _, c := range []string{it.ID, it.Name, it.PackageID, it.BundleID} {
		if c != "" && pinned[strings.ToLower(c)] {
			return true
		}
	}
	return false
}

func computeSummary(items []model.Item) model.Summary {
	s := model.Summary{Scanned: len(items)}
	for _, it := range items {
		switch it.Status {
		case model.StatusOutdated:
			s.Outdated++
		case model.StatusUpToDate:
			s.UpToDate++
		case model.StatusPinned:
			s.Pinned++
		case model.StatusError:
			s.Errors++
		}
	}
	return s
}

func sortItems(items []model.Item) {
	slices.SortFunc(items, func(a, b model.Item) int {
		return cmp.Or(
			cmp.Compare(sourceOrder[a.Source], sourceOrder[b.Source]),
			cmp.Compare(statusOrder[a.Status], statusOrder[b.Status]),
			cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)),
		)
	})
}

func detectMacOSVersion(ctx context.Context) string {
	res, err := execx.Run(ctx, execx.Options{Timeout: 3 * time.Second}, "sw_vers", "-productVersion")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(res.Stdout))
}

type CommandRunner func(ctx context.Context, opts execx.Options, name string, args ...string) (execx.Result, error)

func resolveLookPath(fn func(string) (string, bool)) func(string) (string, bool) {
	if fn != nil {
		return fn
	}
	return execx.LookPath
}

func resolveRunner(fn CommandRunner) CommandRunner {
	if fn != nil {
		return fn
	}
	return execx.Run
}

func resolveTimeout(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}
