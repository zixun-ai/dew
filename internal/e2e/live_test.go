//go:build live

// Package e2e runs the built dew binary against this Mac (or CI runner):
//
//	go test -tags live -count=1 ./internal/e2e/
//
// It is read-only: check, doctor, and `up --all --dry-run` only. Set
// DEW_E2E_REPORT=path to keep the `check --json` output.
package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"dew/internal/appscan"
)

var dewBin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "dew-e2e-")
	if err != nil {
		panic(err)
	}
	dewBin = filepath.Join(dir, "dew")
	build := exec.Command("go", "build", "-o", dewBin, "./cmd/dew")
	build.Dir = filepath.Join("..", "..")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		os.Stderr.Write(out)
		panic(err)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

type runResult struct {
	stdout, stderr []byte
	code           int
}

func runDew(t *testing.T, env []string, args ...string) runResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, dewBin, args...)
	cmd.Env = append(os.Environ(), env...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	res := runResult{stdout: out.Bytes(), stderr: errb.Bytes(), code: cmd.ProcessState.ExitCode()}
	if err != nil && res.code < 0 {
		t.Fatalf("dew %v: %v", args, err)
	}
	return res
}

func TestLiveCheckAndDoctor(t *testing.T) {
	for _, args := range [][]string{{"check"}, {"check", "--deps"}} {
		if r := runDew(t, nil, args...); len(r.stderr) > 0 {
			t.Errorf("dew %v wrote to stderr when piped:\n%s", args, r.stderr)
		}
	}

	r := runDew(t, nil, "check", "--json")
	if len(r.stderr) > 0 {
		t.Errorf("check --json wrote to stderr:\n%s", r.stderr)
	}
	if p := os.Getenv("DEW_E2E_REPORT"); p != "" {
		_ = os.WriteFile(p, r.stdout, 0o644)
	}
	var report struct {
		SchemaVersion int `json:"schema_version"`
		Summary       struct {
			Scanned int `json:"scanned"`
		} `json:"summary"`
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	if err := json.Unmarshal(r.stdout, &report); err != nil {
		t.Fatalf("check --json is not JSON: %v", err)
	}
	if report.SchemaVersion != 1 {
		t.Errorf("schema_version = %d, want 1", report.SchemaVersion)
	}
	if report.Summary.Scanned != len(report.Items) {
		t.Errorf("summary.scanned = %d, items = %d", report.Summary.Scanned, len(report.Items))
	}
	seen := map[string]bool{}
	for _, it := range report.Items {
		if seen[it.ID] {
			t.Errorf("duplicate item id %q (one item per installed app)", it.ID)
		}
		seen[it.ID] = true
	}
	t.Logf("check --json: %d items", len(report.Items))

	doc := runDew(t, nil, "doctor")
	for _, heading := range []string{"Dew Doctor", "Applications Coverage"} {
		if !bytes.Contains(doc.stdout, []byte(heading)) {
			t.Errorf("doctor output lacks %q", heading)
		}
	}
}

type entry struct {
	path  string
	mtime int64
	size  int64
}

func snapshot(t *testing.T) []entry {
	t.Helper()
	home, _ := os.UserHomeDir()
	var out []entry
	for _, dir := range []string{"/Applications", filepath.Join(home, "Applications"),
		"/opt/homebrew/Cellar", "/usr/local/Cellar", "/opt/homebrew/Caskroom", "/usr/local/Caskroom"} {
		ents, _ := os.ReadDir(dir)
		for _, e := range ents {
			if fi, err := os.Lstat(filepath.Join(dir, e.Name())); err == nil {
				out = append(out, entry{fi.Name(), fi.ModTime().UnixNano(), fi.Size()})
			}
		}
	}
	if cfg, err := os.ReadFile(filepath.Join(home, ".config", "dew", "config.toml")); err == nil {
		out = append(out, entry{"config.toml:" + string(cfg), 0, 0})
	}
	return out
}

func TestLiveDryRunChangesNothing(t *testing.T) {
	before := snapshot(t)
	r := runDew(t, nil, "up", "--all", "--dry-run")
	if r.code != 0 {
		t.Fatalf("up --all --dry-run exited %d:\n%s", r.code, r.stderr)
	}
	if !bytes.Contains(r.stdout, []byte("Dry run complete")) && !bytes.Contains(r.stdout, []byte("Nothing to upgrade.")) {
		t.Errorf("unexpected dry-run output:\n%s", r.stdout)
	}
	if after := snapshot(t); !slices.Equal(before, after) {
		t.Error("/Applications, Homebrew Cellar/Caskroom, or dew's config changed during --dry-run")
	}
}

// Keep in step with allowedHosts in internal/archtest.
var fixedHosts = []string{"api.github.com", "registry.npmjs.org", "github.com", "www.npmjs.com"}

func TestLiveNetworkHostsAllowlisted(t *testing.T) {
	feedDomains := map[string]bool{}
	for _, app := range appscan.Scan(appscan.DefaultDirs()) {
		if u, err := url.Parse(app.SUFeedURL); err == nil && u.Hostname() != "" {
			feedDomains[registrable(u.Hostname())] = true
		}
	}

	proxy := startConnectLogger(t)
	env := []string{"HTTP_PROXY=" + proxy.url, "http_proxy=" + proxy.url,
		"HTTPS_PROXY=" + proxy.url, "https_proxy=" + proxy.url}
	runDew(t, env, "check", "--no-cache", "--json")
	runDew(t, env, "doctor")

	hosts := proxy.hosts()
	t.Logf("contacted hosts: %v", hosts)
	for _, h := range hosts {
		if !slices.Contains(fixedHosts, h) && !feedDomains[registrable(h)] {
			t.Errorf("dew contacted %s: not a fixed allowed host and not an installed app's SUFeedURL domain", h)
		}
	}
}

// registrable approximates the registrable domain (last two labels), so a feed on
// updates.vendor.com may redirect to dl.vendor.com.
func registrable(host string) string {
	parts := strings.Split(strings.ToLower(host), ".")
	if len(parts) <= 2 {
		return strings.Join(parts, ".")
	}
	return strings.Join(parts[len(parts)-2:], ".")
}

type connectLogger struct {
	url  string
	mu   sync.Mutex
	seen map[string]bool
}

func (l *connectLogger) hosts() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for h := range l.seen {
		out = append(out, h)
	}
	slices.Sort(out)
	return out
}

// startConnectLogger runs a CONNECT proxy that records each target host and
// tunnels to it (through $HTTPS_PROXY when one is set).
func startConnectLogger(t *testing.T) *connectLogger {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	upstream, _ := url.Parse(cmpOr(os.Getenv("HTTPS_PROXY"), os.Getenv("https_proxy")))
	l := &connectLogger{url: "http://" + ln.Addr().String(), seen: map[string]bool{}}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go l.handle(c, upstream)
		}
	}()
	return l
}

func (l *connectLogger) handle(client net.Conn, upstream *url.URL) {
	defer client.Close()
	br := bufio.NewReader(client)
	head, err := readHead(br)
	if err != nil {
		return
	}
	fields := strings.Fields(strings.SplitN(head, "\r\n", 2)[0])
	if len(fields) < 2 {
		return
	}
	target := fields[1]
	host := target
	if fields[0] != "CONNECT" {
		if u, err := url.Parse(target); err == nil {
			host = u.Host
		}
	}
	hostname, _, err := net.SplitHostPort(host)
	if err != nil {
		hostname = host
	}
	l.mu.Lock()
	l.seen[strings.ToLower(hostname)] = true
	l.mu.Unlock()
	if fields[0] != "CONNECT" {
		return // plain-HTTP requests are logged and refused
	}

	var remote net.Conn
	if upstream != nil && upstream.Host != "" {
		remote, err = net.DialTimeout("tcp", upstream.Host, 10*time.Second)
		if err == nil {
			_, err = io.WriteString(remote, head)
		}
	} else {
		remote, err = net.DialTimeout("tcp", target, 10*time.Second)
		if err == nil {
			_, err = io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n")
		}
	}
	if err != nil {
		return
	}
	defer remote.Close()
	go func() { _, _ = io.Copy(remote, br); remote.Close() }()
	_, _ = io.Copy(client, remote)
}

func readHead(br *bufio.Reader) (string, error) {
	var sb strings.Builder
	for sb.Len() < 64<<10 {
		line, err := br.ReadString('\n')
		sb.WriteString(line)
		if err != nil {
			return "", err
		}
		if line == "\r\n" {
			return sb.String(), nil
		}
	}
	return "", io.ErrShortBuffer
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
