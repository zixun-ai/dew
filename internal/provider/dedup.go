package provider

import (
	"cmp"
	"path/filepath"
	"slices"
	"strings"

	"dew/internal/appscan"
	"dew/internal/model"
)

// Authoritative upgrade channel precedence: mas > brew-cask > brew-formula > sparkle > registry.
var sourceAuthority = map[model.Source]int{
	model.SourceMAS: 5, model.SourceBrewCask: 4, model.SourceBrewFormula: 3,
	model.SourceSparkle: 2, model.SourceRegistry: 1,
}

func Deduplicate(items []model.Item) []model.Item {
	if len(items) <= 1 {
		return items
	}

	ordered := slices.Clone(items)
	slices.SortStableFunc(ordered, func(a, b model.Item) int {
		if c := cmp.Compare(sourceAuthority[b.Source], sourceAuthority[a.Source]); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})

	var merged []model.Item
	byBundle := make(map[string]int)
	byAppPath := make(map[string]int)
	byBinPath := make(map[string]int)
	byBrewPkg := make(map[string]int)

	register := func(idx int, it model.Item) {
		if it.BundleID != "" {
			byBundle[strings.ToLower(it.BundleID)] = idx
		}
		if it.AppPath != "" {
			byAppPath[strings.ToLower(appscan.CanonicalPath(it.AppPath))] = idx
		}
		if it.BinaryPath != "" {
			byBinPath[strings.ToLower(appscan.CanonicalPath(it.BinaryPath))] = idx
		}
		if (it.Source == model.SourceBrewFormula || it.Source == model.SourceBrewCask) && it.PackageID != "" {
			byBrewPkg[strings.ToLower(it.PackageID)] = idx
		}
	}

	for _, cand := range ordered {
		matchIdx := -1
		if cand.BundleID != "" {
			if idx, ok := byBundle[strings.ToLower(cand.BundleID)]; ok {
				matchIdx = idx
			}
		}
		if matchIdx == -1 && cand.AppPath != "" {
			if idx, ok := byAppPath[strings.ToLower(appscan.CanonicalPath(cand.AppPath))]; ok {
				matchIdx = idx
			}
		}
		if matchIdx == -1 && cand.BinaryPath != "" {
			if idx, ok := byBinPath[strings.ToLower(appscan.CanonicalPath(cand.BinaryPath))]; ok {
				matchIdx = idx
			}
		}
		if matchIdx == -1 && cand.Source == model.SourceRegistry {
			if idx, ok := matchBrewCLI(cand, byBrewPkg); ok {
				matchIdx = idx
			}
		}

		if matchIdx == -1 {
			register(len(merged), cand)
			merged = append(merged, cand)
			continue
		}
		merged[matchIdx] = mergePair(merged[matchIdx], cand)
		register(matchIdx, merged[matchIdx])
	}

	return merged
}

func matchBrewCLI(cand model.Item, byBrewPkg map[string]int) (int, bool) {
	if !isHomebrewPath(cand.BinaryPath) {
		return -1, false
	}
	for _, k := range []string{cand.PackageID, strings.TrimPrefix(cand.ID, "registry:"), filepath.Base(cand.BinaryPath)} {
		if k != "" {
			if idx, ok := byBrewPkg[strings.ToLower(k)]; ok {
				return idx, true
			}
		}
	}
	return -1, false
}

func isHomebrewPath(p string) bool {
	if p == "" {
		return false
	}
	sl := filepath.ToSlash(p)
	return strings.HasPrefix(sl, "/opt/homebrew/") ||
		strings.HasPrefix(sl, "/usr/local/Cellar/") ||
		strings.HasPrefix(sl, "/usr/local/Caskroom/")
}

func mergePair(primary, secondary model.Item) model.Item {
	for _, s := range append([]model.Source{secondary.Source}, secondary.SecondarySources...) {
		if s != "" && s != primary.Source && !slices.Contains(primary.SecondarySources, s) {
			primary.SecondarySources = append(primary.SecondarySources, s)
		}
	}
	primary.BundleID = cmp.Or(primary.BundleID, secondary.BundleID)
	primary.AppPath = cmp.Or(primary.AppPath, secondary.AppPath)
	primary.CurrentBuild = cmp.Or(primary.CurrentBuild, secondary.CurrentBuild)
	primary.ReleaseURL = cmp.Or(primary.ReleaseURL, secondary.ReleaseURL)
	primary.DownloadURL = cmp.Or(primary.DownloadURL, secondary.DownloadURL)

	if primary.Status == model.StatusUpToDate && secondary.Status == model.StatusOutdated && secondary.LatestVersion != "" {
		primary.Note = joinNote(primary.Note, string(secondary.Source)+" reports "+secondary.LatestVersion)
	}
	return primary
}

func joinNote(a, b string) string {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	if a == "" {
		return b
	}
	if b == "" || strings.Contains(a, b) {
		return a
	}
	return a + "; " + b
}
