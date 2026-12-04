package provider

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"dew/internal/appscan"
)

const zapLibraryDirs = `Preferences|Saved Application State|Application Scripts|Containers|Caches|Application Support`

var zapBundleIDRe = regexp.MustCompile(
	`/Library/(?:` + zapLibraryDirs + `)/([A-Za-z0-9][A-Za-z0-9_-]*(?:\.[A-Za-z0-9_-]+)+)$`,
)

type CatalogCask struct {
	Token     string
	Version   string
	Homepage  string
	OwnedIDs  map[string]bool // zap bundle IDs and uninstall pkgutil IDs
	WeakIDs   map[string]bool // uninstall quit/launchctl IDs
	AppNames  map[string]bool // lowercased .app basenames from :app / :delete
	Conflicts map[string]bool // lowercased conflicting cask tokens
}

type CaskCatalog struct {
	Available         bool
	UnavailableReason string
	PayloadPath       string
	GeneratedAt       time.Time
	Entries           map[string]CatalogCask
	ByBundleID        map[string][]string
}

func DefaultBrewCacheDir() string {
	if env := strings.TrimSpace(os.Getenv("HOMEBREW_CACHE")); env != "" {
		return env
	}
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, "Library", "Caches", "Homebrew")
	}
	return ""
}

// LoadLocalCaskCatalog reads Homebrew's local packages.*.jws.json.payload directly via its .index.
// Zero subprocesses, zero network requests.
func LoadLocalCaskCatalog(brewCacheDir string) CaskCatalog {
	if brewCacheDir == "" {
		brewCacheDir = DefaultBrewCacheDir()
	}
	if brewCacheDir == "" {
		return CaskCatalog{UnavailableReason: "could not determine Homebrew cache directory"}
	}
	internalDir := filepath.Join(brewCacheDir, "api", "internal")
	matches, err := filepath.Glob(filepath.Join(internalDir, "packages.*.jws.json.payload"))
	if err != nil || len(matches) == 0 {
		return CaskCatalog{UnavailableReason: "local Homebrew API payload not found in " + internalDir}
	}
	slices.SortFunc(matches, func(a, b string) int {
		ia, ea := os.Stat(a)
		ib, eb := os.Stat(b)
		if ea == nil && eb == nil {
			if !ia.ModTime().Equal(ib.ModTime()) {
				if ia.ModTime().After(ib.ModTime()) {
					return -1
				}
				return 1
			}
		}
		return strings.Compare(a, b)
	})
	return LoadCaskCatalogFromFiles(matches[0], matches[0]+".index")
}

func LoadCaskCatalogFromFiles(payloadPath, indexPath string) CaskCatalog {
	cat := CaskCatalog{PayloadPath: payloadPath}
	fail := func(msg string) CaskCatalog { cat.UnavailableReason = msg; return cat }

	idxBytes, err := os.ReadFile(indexPath)
	if err != nil {
		return fail(fmt.Sprintf("missing Homebrew payload index (%s): %v", filepath.Base(indexPath), err))
	}
	var idx struct {
		Version  int                 `json:"version"`
		TopLevel map[string][2]int64 `json:"top_level"`
	}
	if json.Unmarshal(idxBytes, &idx) != nil || idx.Version != 1 {
		return fail("unrecognized Homebrew payload index format")
	}
	caskSpan, ok := idx.TopLevel["casks"]
	if !ok || caskSpan[0] < 0 || caskSpan[1] <= 0 {
		return fail("Homebrew payload index missing valid casks offset")
	}
	f, err := os.Open(payloadPath)
	if err != nil {
		return fail(fmt.Sprintf("open Homebrew payload: %v", err))
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return fail(fmt.Sprintf("stat Homebrew payload: %v", err))
	}
	// Line 1 is the JWS header/signature; Line 2 is the indexed JSON payload.
	line1, err := bufio.NewReader(f).ReadBytes('\n')
	if err != nil || len(line1) == 0 {
		return fail("unrecognized Homebrew payload header line")
	}
	const (
		maxMetaSliceBytes = 1 << 20
		maxCaskSliceBytes = 128 << 20
	)
	baseOff, fileSize := int64(len(line1)), fi.Size()

	if ms, ok := idx.TopLevel["metadata"]; ok && ms[0] >= 0 && ms[1] > 0 &&
		ms[0] <= fileSize-baseOff && ms[1] <= fileSize-baseOff-ms[0] && ms[1] <= maxMetaSliceBytes {
		buf := make([]byte, ms[1])
		var meta struct {
			GeneratedAt int64 `json:"generated_at"`
		}
		if _, err := f.ReadAt(buf, baseOff+ms[0]); err == nil && json.Unmarshal(buf, &meta) == nil && meta.GeneratedAt > 0 {
			cat.GeneratedAt = time.Unix(meta.GeneratedAt, 0)
		}
	}
	if caskSpan[0] > fileSize-baseOff || caskSpan[1] > fileSize-baseOff-caskSpan[0] || caskSpan[1] > maxCaskSliceBytes {
		return fail("Homebrew payload casks slice exceeds file size")
	}
	casksBuf := make([]byte, caskSpan[1])
	if _, err := io.ReadFull(io.NewSectionReader(f, baseOff+caskSpan[0], caskSpan[1]), casksBuf); err != nil {
		return fail(fmt.Sprintf("read Homebrew casks slice: %v", err))
	}
	var rawCasks map[string]rawPayloadCask
	if err := json.Unmarshal(casksBuf, &rawCasks); err != nil {
		return fail(fmt.Sprintf("parse Homebrew casks payload: %v", err))
	}

	cat.Entries, cat.ByBundleID = make(map[string]CatalogCask, len(rawCasks)), make(map[string][]string)
	for tok, rc := range rawCasks {
		if strings.Contains(tok, "@") {
			continue
		}
		entry := parseCatalogCask(tok, rc)
		cat.Entries[tok] = entry
		for bid := range entry.OwnedIDs {
			cat.ByBundleID[bid] = append(cat.ByBundleID[bid], tok)
		}
		for bid := range entry.WeakIDs {
			if !entry.OwnedIDs[bid] {
				cat.ByBundleID[bid] = append(cat.ByBundleID[bid], tok)
			}
		}
	}
	for bid := range cat.ByBundleID {
		slices.Sort(cat.ByBundleID[bid])
	}
	cat.Available = true
	return cat
}

type rawPayloadCask struct {
	Version           string            `json:"version"`
	Homepage          string            `json:"homepage"`
	ConflictsWithArgs map[string]any    `json:"conflicts_with_args"`
	RawArtifacts      []json.RawMessage `json:"raw_artifacts"`
}

func parseCatalogCask(token string, rc rawPayloadCask) CatalogCask {
	cc := CatalogCask{
		Token: token, Version: rc.Version, Homepage: rc.Homepage,
		OwnedIDs: map[string]bool{}, WeakIDs: map[string]bool{},
		AppNames: map[string]bool{}, Conflicts: map[string]bool{},
	}
	for _, key := range []string{":cask", "cask"} {
		for _, s := range extractStringSlice(rc.ConflictsWithArgs[key]) {
			cc.Conflicts[strings.ToLower(s)] = true
		}
	}
	for _, rawArt := range rc.RawArtifacts {
		var elems []json.RawMessage
		var kind string
		if json.Unmarshal(rawArt, &elems) != nil || len(elems) < 2 || json.Unmarshal(elems[0], &kind) != nil {
			continue
		}
		switch kind = strings.TrimPrefix(kind, ":"); kind {
		case "app":
			for _, el := range elems[1:] {
				addAppName(cc.AppNames, el)
			}
		case "uninstall", "zap":
			for _, el := range elems[1:] {
				var m map[string]any
				if json.Unmarshal(el, &m) != nil {
					continue
				}
				for rawK, v := range m {
					vals := extractStringSlice(v)
					switch strings.TrimPrefix(rawK, ":") {
					case "pkgutil":
						addNonWildcardIDs(cc.OwnedIDs, vals)
					case "quit", "launchctl":
						if kind == "zap" {
							addNonWildcardIDs(cc.OwnedIDs, vals)
						} else {
							addNonWildcardIDs(cc.WeakIDs, vals)
						}
					case "trash":
						if kind == "zap" {
							for _, s := range vals {
								clean := strings.TrimSuffix(s, "*")
								clean = strings.TrimSuffix(clean, ".plist")
								clean = strings.TrimSuffix(clean, ".savedState")
								if sub := zapBundleIDRe.FindStringSubmatch(clean); len(sub) >= 2 {
									cc.OwnedIDs[strings.ToLower(sub[1])] = true
								}
							}
						}
					case "delete":
						for _, s := range vals {
							if strings.HasSuffix(strings.ToLower(s), ".app") {
								cc.AppNames[strings.ToLower(filepath.Base(s))] = true
							}
						}
					}
				}
			}
		}
	}
	return cc
}

func addAppName(dst map[string]bool, raw json.RawMessage) {
	var single string
	if err := json.Unmarshal(raw, &single); err == nil {
		if strings.HasSuffix(strings.ToLower(single), ".app") {
			dst[strings.ToLower(filepath.Base(single))] = true
		}
		return
	}
	var arr []json.RawMessage
	if err := json.Unmarshal(raw, &arr); err != nil || len(arr) == 0 {
		return
	}
	if err := json.Unmarshal(arr[0], &single); err == nil && strings.HasSuffix(strings.ToLower(single), ".app") {
		dst[strings.ToLower(filepath.Base(single))] = true
	}
}

func addNonWildcardIDs(dst map[string]bool, vals []string) {
	for _, s := range vals {
		if s != "" && !strings.Contains(s, "*") {
			dst[strings.ToLower(s)] = true
		}
	}
}

func extractStringSlice(v any) []string {
	switch x := v.(type) {
	case string:
		return []string{x}
	case []any:
		out := make([]string, 0, len(x))
		for _, item := range x {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// Resolve matches app by exact BundleID only (never fuzzy app name).
// On multi-cask collision, applies 3 ordered rules: (1) zap/pkgutil ownership,
// (2) single-app over umbrella suite, (3) exact .app filename; leaves remaining ties unbound.
func (c CaskCatalog) Resolve(app appscan.AppBundle) (CatalogCask, []string, bool) {
	if !c.Available || app.BundleID == "" {
		return CatalogCask{}, nil, false
	}
	bid := strings.ToLower(app.BundleID)
	cands := c.ByBundleID[bid]
	if len(cands) <= 1 {
		if len(cands) == 1 {
			return c.Entries[cands[0]], nil, true
		}
		return CatalogCask{}, nil, false
	}

	// Rule 1: zap/pkgutil owners beat uninstall quit/launchctl bystanders.
	cands = narrowCandidates(cands, func(tok string) bool { return c.Entries[tok].OwnedIDs[bid] })
	if len(cands) == 1 {
		return c.Entries[cands[0]], nil, true
	}

	// Rule 2: drop umbrella suite casks (>=3 conflicts conflicting with another candidate) when non-suites exist.
	candSet := make(map[string]bool, len(cands))
	for _, tok := range cands {
		candSet[tok] = true
	}
	cands = narrowCandidates(cands, func(tok string) bool {
		confs := c.Entries[tok].Conflicts
		if len(confs) < 3 {
			return true
		}
		for other := range candSet {
			if other != tok && confs[other] {
				return false
			}
		}
		return true
	})
	if len(cands) == 1 {
		return c.Entries[cands[0]], nil, true
	}

	// Rule 3: exact .app bundle filename match.
	if app.Path != "" {
		appBase := strings.ToLower(filepath.Base(app.Path))
		var hits []string
		for _, tok := range cands {
			if c.Entries[tok].AppNames[appBase] {
				hits = append(hits, tok)
			}
		}
		if len(hits) == 1 {
			return c.Entries[hits[0]], nil, true
		}
	}

	return CatalogCask{}, slices.Clone(cands), false
}

func narrowCandidates(cands []string, keep func(string) bool) []string {
	var kept []string
	for _, tok := range cands {
		if keep(tok) {
			kept = append(kept, tok)
		}
	}
	if len(kept) > 0 && len(kept) < len(cands) {
		return kept
	}
	return cands
}
