package cli

import (
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode"

	"dew/internal/model"
)

var ansiRe = regexp.MustCompile(`\x1b\[[0-9;]*m`)

type ansi struct {
	enabled bool
}

func (a ansi) wrap(code, s string) string {
	if !a.enabled {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

func (a ansi) bold(s string) string   { return a.wrap("1", s) }
func (a ansi) dim(s string) string    { return a.wrap("2", s) }
func (a ansi) green(s string) string  { return a.wrap("32", s) }
func (a ansi) yellow(s string) string { return a.wrap("33", s) }
func (a ansi) cyan(s string) string   { return a.wrap("36", s) }
func (a ansi) red(s string) string    { return a.wrap("31", s) }

// writeTable renders aligned columns using visible character width (ignoring ANSI codes).
func writeTable(w io.Writer, indent string, headers []string, rows [][]string, c ansi) {
	colCount := len(headers)
	widths := make([]int, colCount)
	for i, h := range headers {
		widths[i] = visibleWidth(h)
	}
	for _, row := range rows {
		for i := 0; i < colCount && i < len(row); i++ {
			if vw := visibleWidth(row[i]); vw > widths[i] {
				widths[i] = vw
			}
		}
	}

	writeRow := func(cells []string, isHeader bool) {
		fmt.Fprint(w, indent)
		for i := 0; i < colCount; i++ {
			cell := ""
			if i < len(cells) {
				cell = cells[i]
			}
			rendered := cell
			if isHeader {
				rendered = c.dim(cell)
			}
			fmt.Fprint(w, rendered)
			if i < colCount-1 {
				pad := widths[i] - visibleWidth(cell) + 2
				if pad < 2 {
					pad = 2
				}
				fmt.Fprint(w, strings.Repeat(" ", pad))
			}
		}
		fmt.Fprintln(w)
	}

	writeRow(headers, true)
	for _, row := range rows {
		writeRow(row, false)
	}
}

var eastAsianWide = &unicode.RangeTable{
	R16: []unicode.Range16{
		{0x1100, 0x115F, 1}, {0x231A, 0x231B, 1}, {0x2329, 0x232A, 1}, {0x23E9, 0x23F3, 1},
		{0x2614, 0x2615, 1}, {0x2648, 0x2653, 1}, {0x267F, 0x267F, 1}, {0x2693, 0x2693, 1},
		{0x26A1, 0x26A1, 1}, {0x26AA, 0x26AB, 1}, {0x26BD, 0x26BE, 1}, {0x26C4, 0x26C5, 1},
		{0x26CE, 0x26CE, 1}, {0x26D4, 0x26D4, 1}, {0x26EA, 0x26EA, 1}, {0x26F2, 0x26F3, 1},
		{0x26F5, 0x26F5, 1}, {0x26FA, 0x26FA, 1}, {0x26FD, 0x26FD, 1}, {0x2705, 0x2705, 1},
		{0x270A, 0x270B, 1}, {0x2728, 0x2728, 1}, {0x274C, 0x274C, 1}, {0x274E, 0x274E, 1},
		{0x2753, 0x2755, 1}, {0x2757, 0x2757, 1}, {0x2795, 0x2797, 1}, {0x27B0, 0x27B0, 1},
		{0x27BF, 0x27BF, 1}, {0x2E80, 0x303E, 1}, {0x3041, 0x33FF, 1}, {0x3400, 0x4DBF, 1},
		{0x4E00, 0xA4CF, 1}, {0xA960, 0xA97F, 1}, {0xAC00, 0xD7A3, 1}, {0xF900, 0xFAFF, 1},
		{0xFE10, 0xFE19, 1}, {0xFE30, 0xFE6F, 1}, {0xFF00, 0xFF60, 1}, {0xFFE0, 0xFFE6, 1},
	},
	R32: []unicode.Range32{
		{0x1F300, 0x1FAFF, 1},
		{0x20000, 0x3FFFD, 1},
	},
}

func visibleWidth(s string) int {
	plain := ansiRe.ReplaceAllString(s, "")
	w := 0
	for _, r := range plain {
		w += runeWidth(r)
	}
	return w
}

func runeWidth(r rune) int {
	if r == 0 || unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || unicode.Is(unicode.Cf, r) {
		return 0
	}
	if unicode.Is(eastAsianWide, r) {
		return 2
	}
	return 1
}

func renderCheckReport(w io.Writer, r model.CheckReport, color bool) {
	c := ansi{enabled: color}

	groupOrder := []struct {
		src   model.Source
		title string
	}{
		{model.SourceMAS, "Mac App Store"},
		{model.SourceBrewCask, "Homebrew Casks"},
		{model.SourceSparkle, "macOS Apps (Sparkle)"},
		{model.SourceRegistry, "AI & Dev CLIs"},
		{model.SourceBrewFormula, "Homebrew Formulae"},
	}

	bySource := make(map[model.Source][]model.Item)
	for _, it := range r.Items {
		if it.Status == model.StatusUpToDate {
			continue
		}
		bySource[it.Source] = append(bySource[it.Source], it)
	}

	printedAny := false
	for _, g := range groupOrder {
		items := bySource[g.src]
		if len(items) == 0 {
			continue
		}
		if printedAny {
			fmt.Fprintln(w)
		}
		printedAny = true
		fmt.Fprintf(w, "%s %s\n", c.bold(g.title), c.dim(fmt.Sprintf("(%d)", len(items))))

		rows := make([][]string, 0, len(items))
		for _, it := range items {
			srcText := string(it.Source)
			if len(it.SecondarySources) > 0 {
				sec := make([]string, len(it.SecondarySources))
				for i, s := range it.SecondarySources {
					sec[i] = string(s)
				}
				srcText += " +" + strings.Join(sec, ",")
			}
			rows = append(rows, []string{
				it.Name,
				srcText,
				formatVersionTransition(it, c),
				formatStatus(it, c),
			})
		}
		writeTable(w, "  ", []string{"NAME", "SOURCE", "VERSION", "STATUS"}, rows, c)
	}

	if !printedAny {
		fmt.Fprintln(w, c.green("Everything is up to date."))
	}

	for _, d := range r.Providers {
		if !d.Available && d.Skipped != "" {
			fmt.Fprintf(w, "\n%s %s: %s", c.dim("note:"), d.Source, d.Skipped)
		}
		for _, warn := range d.Warnings {
			fmt.Fprintf(w, "\n%s %s: %s", c.yellow("warn:"), d.Source, warn)
		}
	}

	fmt.Fprintf(w, "\n\n%s\n", formatSummaryLine(r.Summary, c))
}

func formatVersionTransition(it model.Item, c ansi) string {
	cur := it.CurrentVersion
	if cur == "" {
		cur = it.CurrentBuild
	}
	latest := it.LatestVersion
	if latest == "" {
		latest = it.LatestBuild
	}
	if cur == latest && it.CurrentBuild != "" && it.LatestBuild != "" && it.CurrentBuild != it.LatestBuild {
		cur = fmt.Sprintf("%s (%s)", cur, it.CurrentBuild)
		latest = fmt.Sprintf("%s (%s)", latest, it.LatestBuild)
	}
	if latest == "" || cur == latest {
		return cur
	}
	return fmt.Sprintf("%s → %s", cur, c.cyan(latest))
}

func formatStatus(it model.Item, c ansi) string {
	var parts []string
	switch it.Status {
	case model.StatusOutdated:
		if it.UpgradeMode == model.UpgradeManual {
			parts = append(parts, c.yellow("manual"))
		} else {
			parts = append(parts, c.green("outdated"))
		}
	case model.StatusPinned:
		parts = append(parts, c.dim("pinned"))
	case model.StatusError:
		parts = append(parts, c.red("error"))
	}
	if it.Note != "" {
		parts = append(parts, c.dim(it.Note))
	}
	if it.Error != "" {
		parts = append(parts, c.red(it.Error))
	}
	return strings.Join(parts, " · ")
}

func formatSummaryLine(s model.Summary, c ansi) string {
	msg := fmt.Sprintf("Scanned %d items, %d outdated", s.Scanned, s.Outdated)
	if s.Pinned > 0 {
		msg += fmt.Sprintf(", %d pinned", s.Pinned)
	}
	if s.Errors > 0 {
		msg += fmt.Sprintf(", %d errors", s.Errors)
	}
	return c.bold(msg)
}
