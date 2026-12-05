// Package archtest enforces Dew's project-wide rules as tests, so they do not
// have to live in agent instructions. A failure message says why the rule exists;
// change a rule here only with the maintainer's agreement, never to make a diff pass.
package archtest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

const (
	locSoftTarget = 5200
	locHardCap    = 6000
	// locRatchet is the current budget: about 150 lines above the code size at the
	// last review. Growing past it means raising it in the same diff, so the
	// growth is reviewed rather than accumulated.
	locRatchet   = 5600
	maxLineRunes = 140
)

// allowedHosts are the only fixed hosts Dew may contact or open. Everything else
// must come from an installed app's own SUFeedURL. Adding a host is a product
// decision (zero telemetry), not a code fix.
var allowedHosts = []string{
	"api.github.com",     // GitHub Releases API
	"registry.npmjs.org", // npm registry
	"github.com",         // release pages opened in the browser
	"www.npmjs.com",      // package pages opened in the browser
}

type goFile struct {
	path string // slash-separated, relative to the repo root
	src  []byte
	ast  *ast.File
}

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// productionFiles parses every non-test .go file under cmd/ and internal/.
func productionFiles(t *testing.T) []goFile {
	t.Helper()
	root := repoRoot(t)
	fset := token.NewFileSet()
	var files []goFile
	for _, dir := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return err
			}
			src, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			f, err := parser.ParseFile(fset, p, src, parser.ParseComments)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, p)
			files = append(files, goFile{path: filepath.ToSlash(rel), src: src, ast: f})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(files) == 0 {
		t.Fatal("no Go files found; is the test running from internal/archtest?")
	}
	return files
}

func imports(f *ast.File) []string {
	var out []string
	for _, imp := range f.Imports {
		p, _ := strconv.Unquote(imp.Path.Value)
		out = append(out, p)
	}
	return out
}

func TestStdlibOnlyNoCgo(t *testing.T) {
	gomod, err := os.ReadFile(filepath.Join(repoRoot(t), "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	if regexp.MustCompile(`(?m)^\s*require\b`).Match(gomod) {
		t.Error("go.mod has a require directive: Dew is Go standard library only (single static binary, small audit surface)")
	}
	for _, f := range productionFiles(t) {
		for _, imp := range imports(f.ast) {
			if imp == "C" {
				t.Errorf("%s imports \"C\": Dew is built with CGO_ENABLED=0", f.path)
			}
			if first, _, _ := strings.Cut(imp, "/"); strings.Contains(first, ".") {
				t.Errorf("%s imports %s: only the standard library and dew/... are allowed", f.path, imp)
			}
		}
	}
}

// Every subprocess goes through internal/execx, which runs it in its own process
// group with a mandatory timeout and kills the whole group on cancel.
func TestSubprocessesOnlyThroughExecx(t *testing.T) {
	banned := map[string]string{
		"os.StartProcess":  "use execx.Run",
		"syscall.Exec":     "use execx.Run",
		"syscall.ForkExec": "use execx.Run",
	}
	for _, f := range productionFiles(t) {
		inExecx := strings.HasPrefix(f.path, "internal/execx/")
		if !inExecx && slices.Contains(imports(f.ast), "os/exec") {
			t.Errorf("%s imports os/exec: run external commands with execx.Run (process group + timeout)", f.path)
		}
		forEachSelector(f.ast, func(name string, pos token.Pos) {
			if why, ok := banned[name]; ok && !inExecx {
				t.Errorf("%s calls %s: %s", f.path, name, why)
			}
		})
	}
}

// Dew never deletes trees: v0.1 must not remove or overwrite /Applications/*.app,
// and package managers do their own cleanup.
func TestNoRecursiveDeletion(t *testing.T) {
	for _, f := range productionFiles(t) {
		forEachSelector(f.ast, func(name string, pos token.Pos) {
			if name == "os.RemoveAll" {
				t.Errorf("%s calls os.RemoveAll: Dew must not delete directories (and never an .app bundle)", f.path)
			}
		})
	}
}

// Offline-only code paths must not reach the network or spawn processes.
func TestOfflinePackagesStayOffline(t *testing.T) {
	offline := []string{"internal/appscan/", "internal/version/", "internal/model/", "internal/config/",
		"internal/provider/caskcatalog.go", "internal/provider/dedup.go"}
	for _, f := range productionFiles(t) {
		if !slices.ContainsFunc(offline, func(p string) bool { return strings.HasPrefix(f.path, p) }) {
			continue
		}
		for _, imp := range imports(f.ast) {
			if imp == "dew/internal/execx" || imp == "net/http" || imp == "net" || imp == "dew/internal/cache" {
				t.Errorf("%s imports %s: this code must work with zero subprocesses and zero network", f.path, imp)
			}
		}
	}
}

var urlRe = regexp.MustCompile(`https?://[^\s"'` + "`" + `)<>]+`)

func TestNetworkHostsAllowlisted(t *testing.T) {
	check := func(where, text string) {
		for _, raw := range urlRe.FindAllString(text, -1) {
			u, err := url.Parse(raw)
			if err != nil || u.Hostname() == "" {
				continue
			}
			host := strings.ToLower(u.Hostname())
			if host == "127.0.0.1" || host == "localhost" || strings.HasSuffix(host, ".example") {
				continue
			}
			if !slices.Contains(allowedHosts, host) {
				t.Errorf("%s references %s: Dew sends no telemetry and may only contact an app's own SUFeedURL or %v; "+
					"a new host is a product decision, ask the maintainer", where, host, allowedHosts)
			}
		}
	}
	for _, f := range productionFiles(t) {
		ast.Inspect(f.ast, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if s, err := strconv.Unquote(lit.Value); err == nil {
					check(f.path, s)
				}
			}
			return true
		})
	}
	rules, err := os.ReadFile(filepath.Join(repoRoot(t), "internal", "provider", "rules.json"))
	if err != nil {
		t.Fatal(err)
	}
	check("internal/provider/rules.json", string(rules))
}

// The LOC budget keeps v0.1 small. Meet it by cutting features or duplication,
// never by squashing formatting (the line-length rule below guards against that).
func TestCodeSizeBudget(t *testing.T) {
	total := 0
	for _, f := range productionFiles(t) {
		lines := strings.Split(strings.TrimSuffix(string(f.src), "\n"), "\n")
		total += len(lines)
		for i, line := range lines {
			if n := utf8.RuneCountInString(line); n > maxLineRunes {
				t.Errorf("%s:%d is %d characters (max %d)", f.path, i+1, n, maxLineRunes)
			}
		}
	}
	t.Logf("non-test Go lines: %d (soft target %d, hard cap %d)", total, locSoftTarget, locHardCap)
	if total > locHardCap {
		t.Errorf("non-test Go lines = %d, over the %d hard cap", total, locHardCap)
	} else if total > locRatchet {
		t.Errorf("non-test Go lines = %d, over the %d ratchet: simplify or reuse first (a hand-written parser "+
			"or a second copy of existing logic is rarely worth it); raising locRatchet is the maintainer's call",
			total, locRatchet)
	}
}

func forEachSelector(f *ast.File, fn func(name string, pos token.Pos)) {
	ast.Inspect(f, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if id, ok := sel.X.(*ast.Ident); ok {
				fn(id.Name+"."+sel.Sel.Name, sel.Pos())
			}
		}
		return true
	})
}
