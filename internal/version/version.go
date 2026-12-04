package version

import (
	"cmp"
	"regexp"
	"strconv"
	"strings"
)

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
	rank  int
	str   string
}

var (
	parenBuildRe = regexp.MustCompile(`^(.+?)\s*\(([^()]+)\)\s*$`)
	dateDashRe   = regexp.MustCompile(`^\d{4}-\d{1,2}-\d{1,2}(?:[.-]\d+)*$`)
	brewRevRe    = regexp.MustCompile(`^(.+?)_(\d+)$`)
	pureHexRe    = regexp.MustCompile(`^[0-9a-fA-F]{7,40}$`)
	compactPreRe = regexp.MustCompile(`^(\d+)([a-zA-Z]+)(\d*)$`)
)

func SplitComposite(s string) (short, build string) {
	s = strings.TrimSpace(s)
	if m := parenBuildRe.FindStringSubmatch(s); m != nil {
		return strings.TrimSpace(m[1]), strings.TrimSpace(m[2])
	}
	return s, ""
}

func Parse(raw string) Parsed {
	p := Parsed{Raw: raw}
	s := strings.TrimSpace(raw)
	if s == "" {
		return p
	}

	s, p.Build = SplitComposite(s)

	if len(s) >= 2 && (s[0] == 'v' || s[0] == 'V') && s[1] >= '0' && s[1] <= '9' {
		s = s[1:]
	}

	// Strip SemVer "+build" or Homebrew Cask "short,build" suffix.
	for _, sep := range []byte{'+', ','} {
		if idx := strings.IndexByte(s, sep); idx > 0 || (sep == '+' && idx == 0) {
			p.Build = cmp.Or(p.Build, strings.TrimSpace(s[idx+1:]))
			s = s[:idx]
			break
		}
	}

	// Extract Homebrew rebuild revision (e.g. "78.3_1") and numeric underscore build suffixes ("7.0.0_260812_01").
	if m := brewRevRe.FindStringSubmatch(s); m != nil {
		if rev, err := strconv.Atoi(m[2]); err == nil {
			p.Revision = rev
			s = m[1]
		}
	}
	if idx := strings.IndexByte(s, '_'); idx > 0 && isDigitsOrUnderscore(s[idx+1:]) {
		p.Build = cmp.Or(p.Build, strings.ReplaceAll(s[idx+1:], "_", "."))
		s = s[:idx]
	}

	if dateDashRe.MatchString(s) {
		s = strings.ReplaceAll(s, "-", ".")
	}

	coreStr, preStr := s, ""
	if idx := strings.IndexAny(s, "-_"); idx >= 0 {
		coreStr, preStr = s[:idx], s[idx+1:]
	}

	prependPre := func(prefix string) {
		if preStr != "" {
			preStr = prefix + "." + preStr
		} else {
			preStr = prefix
		}
	}

	dotParts := strings.Split(coreStr, ".")
	for i, part := range dotParts {
		if part == "" {
			continue
		}
		if n, err := strconv.Atoi(part); err == nil {
			p.Core = append(p.Core, n)
			continue
		}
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
			prependPre(extra)
			break
		}
		if len(p.Core) > 0 {
			prependPre(strings.Join(dotParts[i:], "."))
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
		p.IsPrerelease = len(p.Prerelease) > 0
	}
	return p
}

func parsePrerelease(s string) []prePart {
	tokens := strings.FieldsFunc(s, func(r rune) bool { return r == '.' || r == '-' || r == '_' })
	out := make([]prePart, 0, len(tokens))
	for _, tok := range tokens {
		if tok == "" {
			continue
		}
		if n, err := strconv.Atoi(tok); err == nil {
			out = append(out, prePart{isNum: true, num: n})
			continue
		}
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
	return prePart{rank: rank, str: low}
}

func IsPrerelease(raw string) bool {
	if Parse(raw).IsPrerelease {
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

func IsComparableBuild(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	// Pure hex strings with letters (e.g. "a1b2c3d") are git hashes, not monotonic builds.
	if pureHexRe.MatchString(s) && strings.ContainsAny(strings.ToLower(s), "abcdef") {
		return false
	}
	return Parse(s).Valid
}

func Compare(a, b string) int {
	pa, pb := Parse(a), Parse(b)
	if !pa.Valid || !pb.Valid {
		return cmp.Compare(strings.TrimSpace(a), strings.TrimSpace(b))
	}

	for i := range max(len(pa.Core), len(pb.Core)) {
		va, vb := 0, 0
		if i < len(pa.Core) {
			va = pa.Core[i]
		}
		if i < len(pb.Core) {
			vb = pb.Core[i]
		}
		if c := cmp.Compare(va, vb); c != 0 {
			return c
		}
	}

	if pa.IsPrerelease != pb.IsPrerelease {
		if pa.IsPrerelease {
			return -1
		}
		return 1
	}
	if pa.IsPrerelease {
		if c := comparePreParts(pa.Prerelease, pb.Prerelease); c != 0 {
			return c
		}
	}
	if c := cmp.Compare(pa.Revision, pb.Revision); c != 0 {
		return c
	}
	if pa.Build != "" && pb.Build != "" && IsComparableBuild(pa.Build) && IsComparableBuild(pb.Build) {
		return Compare(pa.Build, pb.Build)
	}
	return 0
}

func comparePreParts(a, b []prePart) int {
	for i := range min(len(a), len(b)) {
		xa, xb := a[i], b[i]
		if xa.isNum && xb.isNum {
			if c := cmp.Compare(xa.num, xb.num); c != 0 {
				return c
			}
			continue
		}
		if !xa.isNum && !xb.isNum {
			if xa.rank > 0 && xb.rank > 0 {
				if c := cmp.Compare(xa.rank, xb.rank); c != 0 {
					return c
				}
			}
			if c := cmp.Compare(xa.str, xb.str); c != 0 {
				return c
			}
			continue
		}
		// Numeric prerelease identifier has lower precedence than non-numeric (SemVer 2.0).
		if xa.isNum {
			return -1
		}
		return 1
	}
	return cmp.Compare(len(a), len(b))
}

func CompareSparkle(curShort, curBuild, newShort, newBuild string) int {
	curShort, newShort = strings.TrimSpace(curShort), strings.TrimSpace(newShort)
	curBuild, newBuild = strings.TrimSpace(curBuild), strings.TrimSpace(newBuild)

	if curShort != "" && newShort != "" && Parse(curShort).Valid && Parse(newShort).Valid {
		if c := Compare(curShort, newShort); c != 0 {
			return c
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

// CompareAppWithCask compares a local macOS .app's (shortVer, buildVer) against a Homebrew Cask version.
// Returns (cmp, displayCur, comparable). When comparable is false, callers must treat the app as up_to_date.
func CompareAppWithCask(shortVer, buildVer, caskVer string) (int, string, bool) {
	shortVer, buildVer, caskVer = strings.TrimSpace(shortVer), strings.TrimSpace(buildVer), strings.TrimSpace(caskVer)
	pc := Parse(caskVer)
	if !pc.Valid {
		return 0, shortVer, false
	}
	// Some wrappers (e.g. Nutstore: 1.0 / 1.0 vs cask 6.4.8) ship a template Info.plist;
	// comparing that would report an update forever. Only a cask at 2.x or later marks
	// it as a template: a real 1.0.0 app is still compared against 1.0.x / 1.x casks.
	if isPlaceholderVersion(shortVer) && (buildVer == "" || isPlaceholderVersion(buildVer)) && pc.Core[0] >= 2 {
		return 0, shortVer, false
	}
	ps, pb := Parse(shortVer), Parse(buildVer)

	// 1) Direct build match: Office (16.115.3 / 16.115.26112915) or Google Earth Pro (7.3 / 7.3.7.1327).
	if pb.Valid && len(pb.Core) == len(pc.Core) && len(pb.Core) >= 2 &&
		pb.Core[0] == pc.Core[0] && pb.Core[1] == pc.Core[1] {
		lastB := pb.Core[len(pb.Core)-1]
		lastC := pc.Core[len(pc.Core)-1]
		sameLastScale := len(ps.Core) == len(pc.Core) &&
			digitCount(lastB) == digitCount(lastC) &&
			digitCount(ps.Core[len(ps.Core)-1]) != digitCount(lastC)
		useBuild := (shortVer != "" && strings.HasPrefix(buildVer, shortVer+".")) ||
			!ps.Valid ||
			len(ps.Core) < len(pc.Core) ||
			sameLastScale
		if useBuild {
			return Compare(buildVer, caskVer), buildVer, true
		}
	}

	// 2) Glued major+minor build: OneDrive (short=26.213.1101, build=26213.1101.0006 vs cask=26.213.1101.0008).
	if ps.Valid && pb.Valid && len(pc.Core) == len(pb.Core)+1 && len(pc.Core) >= 4 &&
		len(ps.Core) >= 3 && len(ps.Core) < len(pc.Core) &&
		slicesEqual(ps.Core, pc.Core[:len(ps.Core)]) &&
		pb.Core[1] == pc.Core[2] &&
		strconv.Itoa(pc.Core[0])+strconv.Itoa(pc.Core[1]) == strconv.Itoa(pb.Core[0]) {
		parts := []string{strconv.Itoa(pc.Core[0]), strconv.Itoa(pc.Core[1])}
		for _, seg := range pb.Core[1:] {
			parts = append(parts, strconv.Itoa(seg))
		}
		norm := strings.Join(parts, ".")
		return Compare(norm, caskVer), norm, true
	}

	if !ps.Valid {
		return 0, shortVer, false
	}
	// 3) Truncated ShortVersion guard: cask extends ShortVersion with extra segments and build couldn't align.
	if len(pc.Core) > len(ps.Core) && len(ps.Core) > 0 && slicesEqual(ps.Core, pc.Core[:len(ps.Core)]) {
		return 0, shortVer, false
	}
	return Compare(shortVer, caskVer), shortVer, true
}

func isPlaceholderVersion(s string) bool {
	return s == "1" || s == "1.0" || s == "1.0.0"
}

func isDigitsOrUnderscore(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if (s[i] < '0' || s[i] > '9') && s[i] != '_' {
			return false
		}
	}
	return true
}

func slicesEqual(a, b []int) bool {
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func digitCount(n int) int {
	if n < 0 {
		n = -n
	}
	d := 1
	for n >= 10 {
		n /= 10
		d++
	}
	return d
}

func MeetsMinOS(currentOS, minOS string) bool {
	currentOS, minOS = strings.TrimSpace(currentOS), strings.TrimSpace(minOS)
	return minOS == "" || currentOS == "" || Compare(currentOS, minOS) >= 0
}
