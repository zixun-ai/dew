package version

import (
	"regexp"
	"strconv"
	"strings"
)

// Parsed represents a normalized version with optional prerelease and build info.
type Parsed struct {
	Raw          string
	Core         []int
	Prerelease   []prePart
	IsPrerelease bool
	Revision     int
	Build        string
	Valid        bool
}

type prePart struct {
	isNum bool
	num   int
	rank  int // known prerelease stage rank, or 0 for lexical comparison
	str   string
}

var (
	parenBuildRe = regexp.MustCompile(`^(.+?)\s*\(([^()]+)\)\s*$`)
	dateDashRe   = regexp.MustCompile(`^\d{4}-\d{1,2}-\d{1,2}(?:[.-]\d+)*$`)
	brewRevRe    = regexp.MustCompile(`^(.+?)_(\d+)$`)
	pureHexRe    = regexp.MustCompile(`^[0-9a-fA-F]{7,40}$`)
	// Matches embedded letter prerelease markers like 1.2.3b1, 1.2.3rc2, 1.2.3a4
	compactPreRe = regexp.MustCompile(`^(\d+)([a-zA-Z]+)(\d*)$`)
)

// SplitComposite splits "1.2.3 (456)" into ("1.2.3", "456").
func SplitComposite(s string) (short, build string) {
	s = strings.TrimSpace(s)
	if m := parenBuildRe.FindStringSubmatch(s); m != nil {
		return strings.TrimSpace(m[1]), strings.TrimSpace(m[2])
	}
	return s, ""
}

// Parse normalizes a macOS / SemVer / date / build version string.
func Parse(raw string) Parsed {
	p := Parsed{Raw: raw}
	s := strings.TrimSpace(raw)
	if s == "" {
		return p
	}

	short, parenBuild := SplitComposite(s)
	s = short
	p.Build = parenBuild

	// Strip optional leading "v" or "V" when followed by a digit.
	if len(s) >= 2 && (s[0] == 'v' || s[0] == 'V') && s[1] >= '0' && s[1] <= '9' {
		s = s[1:]
	}

	// Strip SemVer "+build" suffix or Homebrew Cask "short,build" suffix.
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		if p.Build == "" {
			p.Build = strings.TrimSpace(s[idx+1:])
		}
		s = s[:idx]
	} else if idx := strings.IndexByte(s, ','); idx > 0 {
		if p.Build == "" {
			p.Build = strings.TrimSpace(s[idx+1:])
		}
		s = s[:idx]
	}

	// Handle Homebrew revision suffixes like "78.3_1" or "0.7.6_4" before prerelease splitting.
	if m := brewRevRe.FindStringSubmatch(s); m != nil {
		if rev, err := strconv.Atoi(m[2]); err == nil {
			p.Revision = rev
			s = m[1]
		}
	}

	// Handle pure ISO-style date versions like "2026-05-14" by turning dashes into dots.
	if dateDashRe.MatchString(s) {
		s = strings.ReplaceAll(s, "-", ".")
	}

	// Split core vs prerelease at first '-' or '_' if present.
	coreStr := s
	preStr := ""
	if idx := strings.IndexAny(s, "-_"); idx >= 0 {
		coreStr = s[:idx]
		preStr = s[idx+1:]
	}

	// Parse dot-separated core segments.
	dotParts := strings.Split(coreStr, ".")
	for i, part := range dotParts {
		if part == "" {
			continue
		}
		if n, err := strconv.Atoi(part); err == nil {
			p.Core = append(p.Core, n)
			continue
		}
		// Handle compact prerelease like "1.2.3rc1" or "1.2.3b2"
		if m := compactPreRe.FindStringSubmatch(part); m != nil {
			if n, err := strconv.Atoi(m[1]); err == nil {
				p.Core = append(p.Core, n)
			}
			extra := m[2]
			if m[3] != "" {
				extra += "." + m[3]
			}
			if i+1 < len(dotParts) {
				extra += "." + strings.Join(dotParts[i+1:], ".")
			}
			if preStr != "" {
				preStr = extra + "." + preStr
			} else {
				preStr = extra
			}
			break
		}
		// Handle dotted prerelease like "1.2.3.beta.1"
		if len(p.Core) > 0 {
			rest := strings.Join(dotParts[i:], ".")
			if preStr != "" {
				preStr = rest + "." + preStr
			} else {
				preStr = rest
			}
			break
		}
		return p
	}

	if len(p.Core) == 0 {
		return p
	}
	p.Valid = true

	if preStr != "" {
		p.Prerelease = parsePrerelease(preStr)
		if len(p.Prerelease) > 0 {
			p.IsPrerelease = true
		}
	}

	return p
}

func parsePrerelease(s string) []prePart {
	tokens := strings.FieldsFunc(s, func(r rune) bool {
		return r == '.' || r == '-' || r == '_'
	})
	out := make([]prePart, 0, len(tokens))
	for _, tok := range tokens {
		if tok == "" {
			continue
		}
		if n, err := strconv.Atoi(tok); err == nil {
			out = append(out, prePart{isNum: true, num: n})
			continue
		}
		// Split alpha+digits like "rc2", "beta1", "b3"
		if alpha, numStr, ok := splitAlphaNum(tok); ok {
			out = append(out, makeAlphaPrePart(alpha))
			if n, err := strconv.Atoi(numStr); err == nil {
				out = append(out, prePart{isNum: true, num: n})
			}
			continue
		}
		out = append(out, makeAlphaPrePart(tok))
	}
	return out
}

func splitAlphaNum(tok string) (string, string, bool) {
	i := 0
	for i < len(tok) && ((tok[i] >= 'a' && tok[i] <= 'z') || (tok[i] >= 'A' && tok[i] <= 'Z')) {
		i++
	}
	if i == 0 || i == len(tok) {
		return "", "", false
	}
	for j := i; j < len(tok); j++ {
		if tok[j] < '0' || tok[j] > '9' {
			return "", "", false
		}
	}
	return tok[:i], tok[i:], true
}

func makeAlphaPrePart(tok string) prePart {
	low := strings.ToLower(tok)
	rank := 0
	switch low {
	case "dev", "nightly", "snapshot", "canary":
		rank = 10
	case "a", "alpha":
		rank = 20
	case "b", "beta":
		rank = 30
	case "pre", "preview":
		rank = 40
	case "rc":
		rank = 50
	}
	return prePart{isNum: false, rank: rank, str: low}
}

// IsPrerelease reports whether raw looks like a prerelease version string.
func IsPrerelease(raw string) bool {
	p := Parse(raw)
	if p.IsPrerelease {
		return true
	}
	low := strings.ToLower(raw)
	for _, kw := range []string{"alpha", "beta", "canary", "nightly", "preview", "snapshot", "-rc", ".rc"} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

// IsComparableBuild reports whether s is a monotonic numeric/dotted build string
// (as opposed to an empty string or random hex git commit hash).
func IsComparableBuild(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	// Pure hex strings with letters (e.g. "a1b2c3d") are git hashes, not monotonic builds.
	if pureHexRe.MatchString(s) && strings.ContainsAny(strings.ToLower(s), "abcdef") {
		return false
	}
	p := Parse(s)
	return p.Valid
}

// Compare compares two version strings.
// Returns -1 if a < b, 0 if a == b, +1 if a > b.
func Compare(a, b string) int {
	pa := Parse(a)
	pb := Parse(b)

	if !pa.Valid || !pb.Valid {
		na := strings.TrimSpace(a)
		nb := strings.TrimSpace(b)
		if na == nb {
			return 0
		}
		if na < nb {
			return -1
		}
		return 1
	}

	// Compare core numeric segments (missing trailing segments treated as 0).
	maxLen := len(pa.Core)
	if len(pb.Core) > maxLen {
		maxLen = len(pb.Core)
	}
	for i := 0; i < maxLen; i++ {
		va, vb := 0, 0
		if i < len(pa.Core) {
			va = pa.Core[i]
		}
		if i < len(pb.Core) {
			vb = pb.Core[i]
		}
		if va < vb {
			return -1
		}
		if va > vb {
			return 1
		}
	}

	// Stable release > prerelease of the same core version.
	if pa.IsPrerelease != pb.IsPrerelease {
		if pa.IsPrerelease {
			return -1
		}
		return 1
	}

	// Both prerelease: compare parts sequentially.
	if pa.IsPrerelease && pb.IsPrerelease {
		if cmp := comparePreParts(pa.Prerelease, pb.Prerelease); cmp != 0 {
			return cmp
		}
	}

	// Compare Homebrew rebuild revision (e.g. 78.3 < 78.3_1 < 78.3_2).
	if pa.Revision != pb.Revision {
		if pa.Revision < pb.Revision {
			return -1
		}
		return 1
	}

	// If both carried parenthesized/explicit numeric builds and core+pre matched, compare builds.
	if pa.Build != "" && pb.Build != "" && IsComparableBuild(pa.Build) && IsComparableBuild(pb.Build) {
		return Compare(pa.Build, pb.Build)
	}

	return 0
}

func comparePreParts(a, b []prePart) int {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	for i := 0; i < n; i++ {
		xa, xb := a[i], b[i]
		if xa.isNum && xb.isNum {
			if xa.num != xb.num {
				if xa.num < xb.num {
					return -1
				}
				return 1
			}
			continue
		}
		if !xa.isNum && !xb.isNum {
			if xa.rank > 0 && xb.rank > 0 && xa.rank != xb.rank {
				if xa.rank < xb.rank {
					return -1
				}
				return 1
			}
			if xa.str != xb.str {
				if xa.str < xb.str {
					return -1
				}
				return 1
			}
			continue
		}
		// Numeric prerelease identifier has lower precedence than non-numeric (SemVer 2.0).
		if xa.isNum {
			return -1
		}
		return 1
	}
	if len(a) < len(b) {
		return -1
	}
	if len(a) > len(b) {
		return 1
	}
	return 0
}

// CompareSparkle compares installed (curShort, curBuild) against candidate (newShort, newBuild).
// Returns -1 if candidate is newer than installed, 0 if equal, +1 if installed is newer.
func CompareSparkle(curShort, curBuild, newShort, newBuild string) int {
	curShort = strings.TrimSpace(curShort)
	newShort = strings.TrimSpace(newShort)
	curBuild = strings.TrimSpace(curBuild)
	newBuild = strings.TrimSpace(newBuild)

	if curShort != "" && newShort != "" {
		psCur := Parse(curShort)
		psNew := Parse(newShort)
		if psCur.Valid && psNew.Valid {
			if cmp := Compare(curShort, newShort); cmp != 0 {
				return cmp
			}
		}
	}

	if IsComparableBuild(curBuild) && IsComparableBuild(newBuild) {
		return Compare(curBuild, newBuild)
	}

	if curShort != "" && newShort != "" {
		return Compare(curShort, newShort)
	}
	if curBuild != "" && newBuild != "" {
		if curBuild == newBuild {
			return 0
		}
		return Compare(curBuild, newBuild)
	}
	return 0
}

// MeetsMinOS returns true when minOS is empty or currentOS >= minOS.
func MeetsMinOS(currentOS, minOS string) bool {
	minOS = strings.TrimSpace(minOS)
	if minOS == "" {
		return true
	}
	currentOS = strings.TrimSpace(currentOS)
	if currentOS == "" {
		return true
	}
	return Compare(currentOS, minOS) >= 0
}
