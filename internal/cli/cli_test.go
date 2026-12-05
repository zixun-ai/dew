package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"dew/internal/appscan"
	"dew/internal/execx"
	"dew/internal/model"
	"dew/internal/provider"
)

type stubProvider struct {
	src      model.Source
	upgraded []string
}

func (s *stubProvider) Name() model.Source { return s.src }
func (s *stubProvider) Check(ctx context.Context, opts provider.Options) provider.Result {
	return provider.Result{Source: s.src, Available: true}
}
func (s *stubProvider) Upgrade(ctx context.Context, item model.Item, dryRun bool) (model.UpgradeAction, error) {
	if !dryRun {
		s.upgraded = append(s.upgraded, item.ID)
	}
	return model.UpgradeAction{
		ItemID:   item.ID,
		Name:     item.Name,
		Source:   item.Source,
		Mode:     item.UpgradeMode,
		DryRun:   dryRun,
		Executed: !dryRun,
		Message:  "ok",
	}, nil
}

func TestPinUnpinCLI(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	var out, errBuf bytes.Buffer

	if code := runPin([]string{"codexbar"}, cfgPath, &out, &errBuf); code != 0 {
		t.Fatalf("pin exit %d: %s", code, errBuf.String())
	}
	out.Reset()
	if code := runPin(nil, cfgPath, &out, &errBuf); code != 0 || !strings.Contains(out.String(), "codexbar") {
		t.Fatalf("pin list exit %d, out=%q", code, out.String())
	}
	out.Reset()
	if code := runUnpin([]string{"codexbar"}, cfgPath, &out, &errBuf); code != 0 {
		t.Fatalf("unpin exit %d: %s", code, errBuf.String())
	}
}

func TestSelectUpgradeItemsAndDryRunSafety(t *testing.T) {
	items := []model.Item{
		{
			ID: "brew-cask:codexbar", Name: "CodexBar", Source: model.SourceBrewCask,
			PackageID: "codexbar", CurrentVersion: "0.71.1", LatestVersion: "0.85.0",
			Status: model.StatusOutdated, UpgradeMode: model.UpgradeAuto,
		},
		{
			ID: "sparkle:com.tw93.MoleApp", Name: "Mole", Source: model.SourceSparkle,
			BundleID: "com.tw93.MoleApp", CurrentVersion: "1.12.1", LatestVersion: "1.22.0",
			Status: model.StatusOutdated, UpgradeMode: model.UpgradeManual,
			DownloadURL: "https://mole.fit/Mole-1.22.0.dmg",
		},
		{
			ID: "brew-cask:calibre", Name: "calibre", Source: model.SourceBrewCask,
			PackageID: "calibre", CurrentVersion: "9.12.0", LatestVersion: "9.19.0",
			Status: model.StatusPinned, Pinned: true, UpgradeMode: model.UpgradeAuto,
		},
	}

	// Naming a manual item still selects it, without --include-manual.
	pick := selectUpgradeItems(items, []string{"codexbar", "Mole", "calibre", "nonexistent"}, false, false)
	sel := pick.selected
	if len(sel) != 2 || len(pick.skippedPinned) != 1 || len(pick.missing) != 1 {
		t.Fatalf("sel=%d skipped=%d missing=%d", len(sel), len(pick.skippedPinned), len(pick.missing))
	}

	brewStub := &stubProvider{src: model.SourceBrewCask}
	sparkleStub := &stubProvider{src: model.SourceSparkle}
	eng := &provider.Engine{Providers: []provider.Provider{brewStub, sparkleStub}}

	var out, errBuf bytes.Buffer
	// Dry run must NOT execute upgrades.
	code := executeUpgradePlan(context.Background(), eng, sel, true, false, nil, &out, &errBuf)
	if code != 0 {
		t.Fatalf("dry-run exit %d", code)
	}
	if len(brewStub.upgraded) != 0 || len(sparkleStub.upgraded) != 0 {
		t.Fatal("dry-run must not execute upgrades")
	}
	if !strings.Contains(out.String(), "never overwrites /Applications/*.app") {
		t.Fatalf("expected safety note in plan output: %s", out.String())
	}

	// Confirmation declined ("n") must abort without executing.
	out.Reset()
	code = executeUpgradePlan(context.Background(), eng, sel, false, false, strings.NewReader("n\n"), &out, &errBuf)
	if code != 0 || len(brewStub.upgraded) != 0 {
		t.Fatalf("expected clean abort on 'n', code=%d upgraded=%v", code, brewStub.upgraded)
	}

	// --yes executes both actions via their respective providers.
	out.Reset()
	code = executeUpgradePlan(context.Background(), eng, sel, false, true, nil, &out, &errBuf)
	if code != 0 || len(brewStub.upgraded) != 1 || len(sparkleStub.upgraded) != 1 {
		t.Fatalf("expected --yes execution, code=%d brew=%v sparkle=%v", code, brewStub.upgraded, sparkleStub.upgraded)
	}
}

func TestWriteTableANSIAlignment(t *testing.T) {
	var buf bytes.Buffer
	c := ansi{enabled: true}
	writeTable(&buf, "  ", []string{"NAME", "VERSION"}, [][]string{
		{"CodexBar", "0.71.1 → " + c.cyan("0.85.0")},
		{"Dia", "1.59.0 → " + c.cyan("1.60.1")},
	}, c)
	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 lines, got %d", len(lines))
	}
	// Strip ANSI and verify the VERSION column starts at the exact same offset on every row.
	colPos := func(line, needle string) int {
		return strings.Index(ansiRe.ReplaceAllString(line, ""), needle)
	}
	hPos := colPos(lines[0], "VERSION")
	r1Pos := colPos(lines[1], "0.71.1")
	r2Pos := colPos(lines[2], "1.59.0")
	if hPos != r1Pos || r1Pos != r2Pos {
		t.Fatalf("columns misaligned with ANSI: header=%d row1=%d row2=%d\n%s", hPos, r1Pos, r2Pos, buf.String())
	}
}

func TestVisibleWidthEastAsianAndEmoji(t *testing.T) {
	tests := []struct {
		s    string
		want int
	}{
		{"CodexBar", 8},
		{"微信", 4},
		{"微信 WeChat", 11},
		{"（测试）", 8},
		{"🚀 Dew", 6},
		{"\x1b[36m中文\x1b[0m", 4},
		{"e\u0301", 1},
	}
	for _, tc := range tests {
		if got := visibleWidth(tc.s); got != tc.want {
			t.Errorf("visibleWidth(%q) = %d, want %d", tc.s, got, tc.want)
		}
	}
}

func TestWriteTableCJKAndEmojiAlignment(t *testing.T) {
	var buf bytes.Buffer
	c := ansi{enabled: false}
	writeTable(&buf, "  ", []string{"NAME", "VERSION"}, [][]string{
		{"CodexBar", "1.0.0"},
		{"微信", "4.2.0"},
		{"🚀 Dew", "0.1.0"},
	}, c)
	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 lines, got %d", len(lines))
	}
	cellCol := func(line, needle string) int {
		idx := strings.Index(line, needle)
		if idx < 0 {
			return -1
		}
		return visibleWidth(line[:idx])
	}
	wantCol := cellCol(lines[0], "VERSION")
	for i, needle := range []string{"1.0.0", "4.2.0", "0.1.0"} {
		if got := cellCol(lines[i+1], needle); got != wantCol {
			t.Fatalf("row %d misaligned: col=%d want=%d\n%s", i+1, got, wantCol, buf.String())
		}
	}
}

func TestRenderCheckReportFoldsDependencyFormulae(t *testing.T) {
	rep := model.CheckReport{
		SchemaVersion: model.SchemaVersion,
		Summary:       model.Summary{Scanned: 3, Outdated: 3},
		Items: []model.Item{
			{ID: "brew-formula:go", Name: "go", Source: model.SourceBrewFormula, CurrentVersion: "1.25.6", LatestVersion: "1.27.4", Status: model.StatusOutdated, IsDependency: false},
			{ID: "brew-formula:abseil", Name: "abseil", Source: model.SourceBrewFormula, CurrentVersion: "20260107.1", LatestVersion: "20260817.0", Status: model.StatusOutdated, IsDependency: true, Note: "dependency"},
			{ID: "brew-formula:brotli", Name: "brotli", Source: model.SourceBrewFormula, CurrentVersion: "1.2.0", LatestVersion: "1.2.1", Status: model.StatusOutdated, IsDependency: true, Note: "dependency"},
		},
	}

	var folded bytes.Buffer
	renderCheckReport(&folded, rep, false, false)
	if strings.Contains(folded.String(), "abseil") || strings.Contains(folded.String(), "brotli") {
		t.Fatalf("folded output must hide dependency formulae:\n%s", folded.String())
	}
	if !strings.Contains(folded.String(), "+ 2 dependency formulae outdated (run 'dew check --deps' to expand)") {
		t.Fatalf("folded output missing dependency summary:\n%s", folded.String())
	}
	if !strings.Contains(folded.String(), "go") {
		t.Fatalf("folded output must still show direct formula 'go':\n%s", folded.String())
	}

	var expanded bytes.Buffer
	renderCheckReport(&expanded, rep, false, true)
	if !strings.Contains(expanded.String(), "abseil") || !strings.Contains(expanded.String(), "brotli") {
		t.Fatalf("--deps output must show all dependency formulae:\n%s", expanded.String())
	}
}

func TestProgressWriterOverwritesAndClears(t *testing.T) {
	var buf bytes.Buffer
	pw := newProgressWriter(&buf, 2)
	pw.Update(1, 2, model.SourceSparkle)
	pw.Update(2, 2, model.SourceBrewCask)
	pw.Clear()
	out := buf.String()
	if !strings.Contains(out, "\r\x1b[KScanning (0/2)...") ||
		!strings.Contains(out, "\r\x1b[KScanning (1/2) — sparkle...") ||
		!strings.HasSuffix(out, "\r\x1b[K") {
		t.Fatalf("unexpected progress output: %q", out)
	}
}

func TestRenderDoctorCaskStaleness(t *testing.T) {
	now := time.Date(2026, 12, 4, 19, 0, 0, 0, time.UTC)

	var freshBuf bytes.Buffer
	renderDoctorAt(&freshBuf, doctorReport{
		CatalogAvailable:   true,
		CatalogCount:       7606,
		CatalogGeneratedAt: now.Add(-48 * time.Hour),
	}, ansi{enabled: false}, now)
	if !strings.Contains(freshBuf.String(), "updated ") || strings.Contains(freshBuf.String(), "brew update") {
		t.Fatalf("fresh catalog should show timestamp without brew update warning:\n%s", freshBuf.String())
	}

	var staleBuf bytes.Buffer
	renderDoctorAt(&staleBuf, doctorReport{
		CatalogAvailable:   true,
		CatalogCount:       7606,
		CatalogGeneratedAt: now.Add(-9 * 24 * time.Hour),
	}, ansi{enabled: false}, now)
	if !strings.Contains(staleBuf.String(), "brew update") || !strings.Contains(staleBuf.String(), "9d old") {
		t.Fatalf("stale catalog (>7d) must warn user to run 'brew update':\n%s", staleBuf.String())
	}
}

type hangingUpgradeProvider struct {
	pidFile string
}

func (h *hangingUpgradeProvider) Name() model.Source { return model.SourceBrewFormula }
func (h *hangingUpgradeProvider) Check(context.Context, provider.Options) provider.Result {
	return provider.Result{Source: model.SourceBrewFormula, Available: true}
}
func (h *hangingUpgradeProvider) Upgrade(ctx context.Context, item model.Item, dryRun bool) (model.UpgradeAction, error) {
	action := model.UpgradeAction{ItemID: item.ID, Name: item.Name, Source: item.Source, Mode: model.UpgradeAuto, DryRun: dryRun}
	_, err := execx.Run(ctx, execx.Options{Timeout: 30 * time.Second},
		"sh", "-c", `sleep 30 & echo $! > "$1"; wait`, "--", h.pidFile)
	return action, err
}

func TestExecuteUpgradePlanCancelKillsProcessGroup(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	eng := &provider.Engine{Providers: []provider.Provider{&hangingUpgradeProvider{pidFile: pidFile}}}
	items := []model.Item{{
		ID: "brew-formula:fake", Name: "fake", Source: model.SourceBrewFormula,
		CurrentVersion: "1.0.0", LatestVersion: "1.1.0", Status: model.StatusOutdated, UpgradeMode: model.UpgradeAuto,
	}}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var out, errBuf bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- executeUpgradePlan(ctx, eng, items, false, true, nil, &out, &errBuf)
	}()

	// Wait for the fake upgrade subprocess to spawn its background child and record its PID.
	var childPID int
	waitDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(waitDeadline) {
		if raw, err := os.ReadFile(pidFile); err == nil {
			if pid, parseErr := strconv.Atoi(strings.TrimSpace(string(raw))); parseErr == nil && pid > 0 {
				childPID = pid
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	if childPID == 0 {
		cancel()
		t.Fatal("timed out waiting for fake upgrade child process PID")
	}

	// Simulate Ctrl-C cancellation while dew up is executing.
	cancel()

	select {
	case code := <-done:
		if code != exitInterrupted {
			t.Fatalf("exit code on cancellation = %d, want %d", code, exitInterrupted)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("executeUpgradePlan did not exit promptly after context cancel")
	}

	// Verify the entire process group (including background sleep child) was terminated.
	killDeadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(killDeadline) {
		if err := syscall.Kill(childPID, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := syscall.Kill(childPID, 0); err == nil {
		_ = syscall.Kill(childPID, syscall.SIGKILL)
		t.Fatalf("orphan child process %d survived dew up cancellation", childPID)
	}
}

func TestInterruptedCheckAndUpExitNonZeroWithoutReport(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cfg := filepath.Join(t.TempDir(), "config.toml")

	for name, run := range map[string]func(stdout, stderr *bytes.Buffer) int{
		"check": func(o, e *bytes.Buffer) int { return runCheck(ctx, []string{"--json"}, cfg, o, e) },
		"up": func(o, e *bytes.Buffer) int {
			return runUp(ctx, []string{"--all", "--dry-run"}, cfg, strings.NewReader(""), o, e)
		},
	} {
		var stdout, stderr bytes.Buffer
		if rc := run(&stdout, &stderr); rc != exitInterrupted {
			t.Errorf("%s: rc = %d, want %d", name, rc, exitInterrupted)
		}
		if stdout.Len() != 0 {
			t.Errorf("%s: an interrupted run must not print a report, got %d bytes", name, stdout.Len())
		}
		if !strings.Contains(stderr.String(), "interrupted") {
			t.Errorf("%s: stderr = %q, want an interrupted message", name, stderr.String())
		}
	}
}

// cancelingProvider simulates Ctrl-C arriving while its first upgrade runs.
type cancelingProvider struct {
	stubProvider
	cancel context.CancelFunc
}

func (p *cancelingProvider) Upgrade(ctx context.Context, item model.Item, dryRun bool) (model.UpgradeAction, error) {
	p.upgraded = append(p.upgraded, item.ID)
	p.cancel()
	return model.UpgradeAction{}, ctx.Err()
}

func TestExecuteUpgradePlanStopsAfterInterrupt(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	prov := &cancelingProvider{stubProvider: stubProvider{src: model.SourceBrewFormula}, cancel: cancel}
	eng := &provider.Engine{Providers: []provider.Provider{prov}}
	var items []model.Item
	for _, name := range []string{"a", "b", "c"} {
		items = append(items, model.Item{
			ID: "brew-formula:" + name, Name: name, Source: model.SourceBrewFormula,
			Status: model.StatusOutdated, UpgradeMode: model.UpgradeAuto,
		})
	}

	var out, errBuf bytes.Buffer
	if rc := executeUpgradePlan(ctx, eng, items, false, true, nil, &out, &errBuf); rc != exitInterrupted {
		t.Fatalf("rc = %d, want %d", rc, exitInterrupted)
	}
	if len(prov.upgraded) != 1 {
		t.Fatalf("upgrades attempted after Ctrl-C: %v", prov.upgraded)
	}
	if !strings.Contains(errBuf.String(), "2 of 3 action(s) not started") {
		t.Fatalf("stderr = %q, want the remaining actions reported", errBuf.String())
	}
}

func upgradeFixture() []model.Item {
	mk := func(id, name string, src model.Source, status model.Status, mode model.UpgradeMode) model.Item {
		return model.Item{ID: id, Name: name, Source: src, PackageID: name, Status: status, UpgradeMode: mode,
			CurrentVersion: "1.0", LatestVersion: "2.0"}
	}
	return []model.Item{
		mk("brew-cask:iterm2", "iterm2", model.SourceBrewCask, model.StatusOutdated, model.UpgradeAuto),
		mk("brew-formula:tmux", "tmux", model.SourceBrewFormula, model.StatusOutdated, model.UpgradeAuto),
		mk("brew-cask:zed", "zed", model.SourceBrewCask, model.StatusOutdated, model.UpgradeAuto),
		mk("sparkle:mole", "Mole", model.SourceSparkle, model.StatusOutdated, model.UpgradeManual),
		mk("brew-formula:go", "go", model.SourceBrewFormula, model.StatusOutdated, model.UpgradeAuto),
		mk("brew-cask:calibre", "calibre", model.SourceBrewCask, model.StatusPinned, model.UpgradeAuto),
		mk("registry:qgis", "QGIS", model.SourceRegistry, model.StatusOutdated, model.UpgradeManual),
		mk("brew-formula:git", "git", model.SourceBrewFormula, model.StatusUpToDate, model.UpgradeAuto),
	}
}

func itemNames(items []model.Item) string {
	var names []string
	for _, it := range items {
		names = append(names, it.Name)
	}
	return strings.Join(names, ",")
}

func TestSelectAllSkipsManualAndReportsPinned(t *testing.T) {
	pick := selectUpgradeItems(upgradeFixture(), nil, true, false)
	if got := itemNames(pick.selected); got != "iterm2,tmux,zed,go" {
		t.Fatalf("--all selected %s, want only the auto items", got)
	}
	if got := itemNames(pick.skippedManual); got != "Mole,QGIS" {
		t.Fatalf("--all skipped manual %s, want Mole,QGIS", got)
	}
	if got := itemNames(pick.skippedPinned); got != "calibre" {
		t.Fatalf("--all skipped pinned %s, want calibre", got)
	}

	pick = selectUpgradeItems(upgradeFixture(), nil, true, true)
	if got := itemNames(pick.selected); got != "iterm2,tmux,zed,Mole,go,QGIS" || len(pick.skippedManual) != 0 {
		t.Fatalf("--all --include-manual selected %s (skipped %d)", got, len(pick.skippedManual))
	}
}

func TestUpgradePlanBatchesBrewPackages(t *testing.T) {
	pick := selectUpgradeItems(upgradeFixture(), nil, true, true)
	var cmds []string
	for _, st := range planUpgradeSteps(pick.selected) {
		cmds = append(cmds, st.command())
	}
	// Brew packages of one kind share a step; every other item keeps its own.
	if got := strings.Join(cmds, "|"); got != "brew upgrade --cask iterm2 zed|brew upgrade tmux go|update inside app|manual" {
		t.Fatalf("steps = %q, want two brew batches then one step per manual item", got)
	}

	var batches []string
	eng := &provider.Engine{Providers: []provider.Provider{
		&batchStub{stubProvider: stubProvider{src: model.SourceBrewCask}, batches: &batches},
		&batchStub{stubProvider: stubProvider{src: model.SourceBrewFormula}, batches: &batches},
	}}
	brewOnly := selectUpgradeItems(upgradeFixture(), nil, true, false).selected

	var out, errBuf bytes.Buffer
	if rc := executeUpgradePlan(context.Background(), eng, brewOnly, true, false, nil, &out, &errBuf); rc != 0 {
		t.Fatalf("dry-run rc = %d", rc)
	}
	for _, c := range []string{"brew upgrade --cask iterm2 zed", "brew upgrade tmux go"} {
		if !strings.Contains(out.String(), c) {
			t.Fatalf("dry-run plan does not show the real command %q:\n%s", c, out.String())
		}
	}
	if len(batches) != 0 {
		t.Fatal("dry-run must not execute upgrades")
	}

	out.Reset()
	if rc := executeUpgradePlan(context.Background(), eng, brewOnly, false, true, nil, &out, &errBuf); rc != 0 {
		t.Fatalf("rc = %d, stderr: %s", rc, errBuf.String())
	}
	if got := strings.Join(batches, "|"); got != "iterm2,zed|tmux,go" {
		t.Fatalf("batches = %q, want one cask batch and one formula batch", got)
	}
}

// batchStub records each batch it is asked to upgrade.
type batchStub struct {
	stubProvider
	batches *[]string
}

func (b *batchStub) UpgradeBatch(ctx context.Context, items []model.Item, dryRun bool) (model.UpgradeAction, error) {
	if !dryRun {
		*b.batches = append(*b.batches, itemNames(items))
	}
	return model.UpgradeAction{Executed: !dryRun, Message: "ok"}, nil
}

func TestDoctorCoverageCountsEachAppOnce(t *testing.T) {
	tests := []struct {
		name                                  string
		mas, brew, sparkle, registry, builtin bool
		ambiguous                             bool
		want                                  coverageClass
	}{
		{"App Store app also in a cask", true, true, false, false, false, false, coverMAS},
		{"cask app that also has a Sparkle feed", false, true, true, false, false, false, coverBrewCask},
		{"Sparkle app also matched by a registry rule", false, false, true, true, false, false, coverSparkle},
		{"registry only", false, false, false, true, false, false, coverRegistry},
		{"Apple app", false, false, false, false, true, false, coverAppleBuiltin},
		{"bundle ID shared by several casks", false, false, false, false, false, true, coverAmbiguous},
		{"nothing knows it", false, false, false, false, false, false, coverUnrecognized},
	}
	for _, tc := range tests {
		if got := classifyCoverage(tc.mas, tc.brew, tc.sparkle, tc.registry, tc.builtin, tc.ambiguous); got != tc.want {
			t.Errorf("%s: class %v, want %v", tc.name, got, tc.want)
		}
	}

	var buf bytes.Buffer
	renderDoctorAt(&buf, doctorReport{
		TotalApps: 10, MASReceiptApps: 1, BrewCaskApps: 2, SparkleApps: 2, RegistryApps: 1, AppleBuiltinApps: 2,
		AmbiguousApps:    []ambiguousApp{{App: appscan.AppBundle{Name: "Twin"}, Candidates: []string{"a", "b"}}},
		UnrecognizedApps: []appscan.AppBundle{{Name: "Odd"}},
	}, ansi{enabled: false}, time.Now())
	want := "scanned 10 bundles: 2 brew-cask, 2 sparkle, 1 registry, 1 app-store, 2 apple-builtin, 1 ambiguous, 1 unrecognized"
	if !strings.Contains(buf.String(), want) {
		t.Fatalf("coverage line missing %q:\n%s", want, buf.String())
	}
}

func TestSummaryLinePluralizesErrors(t *testing.T) {
	c := ansi{enabled: false}
	if got := formatSummaryLine(model.Summary{Scanned: 3, Errors: 1}, c); !strings.HasSuffix(got, ", 1 error") {
		t.Errorf("one error: %q", got)
	}
	if got := formatSummaryLine(model.Summary{Scanned: 3, Errors: 2}, c); !strings.HasSuffix(got, ", 2 errors") {
		t.Errorf("two errors: %q", got)
	}
}

func TestReorderFlagsStopsAtDoubleDash(t *testing.T) {
	got := strings.Join(reorderFlags([]string{"tmux", "--dry-run", "--", "-weird-name", "--yes"}), " ")
	if want := "--dry-run -- tmux -weird-name --yes"; got != want {
		t.Fatalf("reorderFlags = %q, want %q", got, want)
	}
}
