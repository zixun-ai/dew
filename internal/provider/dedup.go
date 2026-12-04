package provider

import (
	"path/filepath"
	"sort"
	"strings"

	"dew/internal/appscan"
	"dew/internal/model"
)

// sourceAuthority defines the authoritative upgrade channel precedence:
// mas > brew-cask > brew-formula > sparkle > registry.
func sourceAuthority(s model.Source) int {
	switch s {
	case model.SourceMAS:
		return 5
	case model.SourceBrewCask:
		return 4
	case model.SourceBrewFormula:
		return 3
	case model.SourceSparkle:
		return 2
	case model.SourceRegistry:
		return 1
	default:
		return 0
	}
}

// deduplicateItems merges duplicate items across providers using:
// 1) BundleID, 2) Canonical AppPath, 3) Brew-managed CLI binary / formula overlap.
func deduplicateItems(items []model.Item) []model.Item {
	if len(items) <= 1 {
		return items
	}

	// Sort copy by descending authority so the highest-authority item is inserted first.
	ordered := make([]model.Item, len(items))
	copy(ordered, items)
	sort.SliceStable(ordered, func(i, j int) bool {
		ai, aj := sourceAuthority(ordered[i].Source), sourceAuthority(ordered[j].Source)
		if ai != aj {
			return ai > aj
		}
		return ordered[i].ID < ordered[j].ID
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

		// Key 1: Bundle ID
		if cand.BundleID != "" {
			if idx, ok := byBundle[strings.ToLower(cand.BundleID)]; ok {
				matchIdx = idx
			}
		}

		// Key 2: Canonical .app path
		if matchIdx == -1 && cand.AppPath != "" {
			if idx, ok := byAppPath[strings.ToLower(appscan.CanonicalPath(cand.AppPath))]; ok {
				matchIdx = idx
			}
		}

		// Key 3: Exact binary path or Homebrew-managed CLI formula overlap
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
			idx := len(merged)
			merged = append(merged, cand)
			register(idx, cand)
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
	keys := []string{
		strings.ToLower(cand.PackageID),
		strings.ToLower(strings.TrimPrefix(cand.ID, "registry:")),
		strings.ToLower(filepath.Base(cand.BinaryPath)),
	}
	for _, k := range keys {
		if k == "" {
			continue
		}
		if idx, ok := byBrewPkg[k]; ok {
			return idx, true
		}
	}
	return -1, false
}

func isHomebrewPath(p string) bool {
	if p == "" {
		return false
	}
	sl := filepath.ToSlash(p)
	return strings.HasPrefix(sl, "/opt/homebrew/") || strings.HasPrefix(sl, "/usr/local/Cellar/") || strings.HasPrefix(sl, "/usr/local/Caskroom/")
}

func mergePair(primary, secondary model.Item) model.Item {
	// Record secondary source without duplicates.
	if secondary.Source != "" && secondary.Source != primary.Source {
		if !containsSource(primary.SecondarySources, secondary.Source) {
			primary.SecondarySources = append(primary.SecondarySources, secondary.Source)
		}
	}
	for _, s := range secondary.SecondarySources {
		if s != "" && s != primary.Source && !containsSource(primary.SecondarySources, s) {
			primary.SecondarySources = append(primary.SecondarySources, s)
		}
	}

	// Fill missing metadata from secondary.
	if primary.BundleID == "" {
		primary.BundleID = secondary.BundleID
	}
	if primary.AppPath == "" {
		primary.AppPath = secondary.AppPath
	}
	if primary.CurrentBuild == "" {
		primary.CurrentBuild = secondary.CurrentBuild
	}
	if primary.ReleaseURL == "" {
		primary.ReleaseURL = secondary.ReleaseURL
	}
	if primary.DownloadURL == "" {
		primary.DownloadURL = secondary.DownloadURL
	}

	if primary.Status == model.StatusUpToDate && secondary.Status == model.StatusOutdated && secondary.LatestVersion != "" {
		primary.Note = joinNote(primary.Note, string(secondary.Source)+" reports "+secondary.LatestVersion)
	}

	return primary
}

func containsSource(list []model.Source, s model.Source) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func joinNote(a, b string) string {
	a = strings.TrimSpace(a)
	b = strings.TrimSpace(b)
	if a == "" {
		return b
	}
	if b == "" || strings.Contains(a, b) {
		return a
	}
	return a + "; " + b
}
