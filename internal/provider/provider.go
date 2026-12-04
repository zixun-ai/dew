package provider

import (
	"context"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"dew/internal/appscan"
	"dew/internal/execx"
	"dew/internal/model"
)

// Options holds shared scan inputs passed to every Provider.
type Options struct {
	IncludePrerelease bool
	NoCache           bool
	Apps              []appscan.AppBundle
	MacOSVersion      string
	Arch              string
}

// Result is returned by a single Provider.Check invocation.
type Result struct {
	Source    model.Source
	Available bool
	Skipped   string
	Duration  time.Duration
	Items     []model.Item
	Warnings  []string
}

// Provider decouples each update source (Homebrew, Sparkle, MAS, Registry).
type Provider interface {
	Name() model.Source
	Check(ctx context.Context, opts Options) Result
	Upgrade(ctx context.Context, item model.Item, dryRun bool) (model.UpgradeAction, error)
}

// Engine orchestrates concurrent provider checks, deduplication, and pinning.
type Engine struct {
	Providers []Provider
	AppDirs   []string
	Pinned    map[string]bool
}

// Check runs all providers concurrently and builds a canonical CheckReport.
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
	var wg sync.WaitGroup
	for i, p := range e.Providers {
		wg.Add(1)
		go func(idx int, prov Provider) {
			defer wg.Done()
			start := time.Now()
			res := prov.Check(ctx, opts)
			if res.Source == "" {
				res.Source = prov.Name()
			}
			if res.Duration == 0 {
				res.Duration = time.Since(start)
			}
			results[idx] = res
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

// FindProvider returns the registered provider for a given source.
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
	candidates := []string{
		strings.ToLower(it.ID),
		strings.ToLower(it.Name),
		strings.ToLower(it.PackageID),
		strings.ToLower(it.BundleID),
	}
	for _, c := range candidates {
		if c != "" && pinned[c] {
			return true
		}
	}
	return false
}

func computeSummary(items []model.Item) model.Summary {
	var s model.Summary
	s.Scanned = len(items)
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
	sourceOrder := map[model.Source]int{
		model.SourceMAS:         1,
		model.SourceBrewCask:    2,
		model.SourceSparkle:     3,
		model.SourceRegistry:    4,
		model.SourceBrewFormula: 5,
	}
	statusOrder := map[model.Status]int{
		model.StatusOutdated: 1,
		model.StatusPinned:   2,
		model.StatusError:    3,
		model.StatusUpToDate: 4,
	}
	sort.Slice(items, func(i, j int) bool {
		if sourceOrder[items[i].Source] != sourceOrder[items[j].Source] {
			return sourceOrder[items[i].Source] < sourceOrder[items[j].Source]
		}
		if statusOrder[items[i].Status] != statusOrder[items[j].Status] {
			return statusOrder[items[i].Status] < statusOrder[items[j].Status]
		}
		return strings.ToLower(items[i].Name) < strings.ToLower(items[j].Name)
	})
}

func detectMacOSVersion(ctx context.Context) string {
	res, err := execx.Run(ctx, execx.Options{Timeout: 3 * time.Second}, "sw_vers", "-productVersion")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(res.Stdout))
}

// Deduplicate merges duplicate items across sources.
func Deduplicate(items []model.Item) []model.Item {
	return deduplicateItems(items)
}
