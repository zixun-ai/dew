package provider

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"dew/internal/cache"
	"dew/internal/execx"
	"dew/internal/model"
)

// probeFixture is a registry provider for one npm CLI whose binary is a real file,
// so the probe cache can key on its size and modification time.
type probeFixture struct {
	p      *RegistryProvider
	bin    string
	calls  int
	failOn map[int]bool
}

func newProbeFixture(t *testing.T) *probeFixture {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"latest":"2.0.0"}`))
	}))
	t.Cleanup(srv.Close)
	f := &probeFixture{bin: filepath.Join(t.TempDir(), "tool"), failOn: map[int]bool{}}
	if err := os.WriteFile(f.bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.p = &RegistryProvider{
		Client:          cache.New(t.TempDir(), 5*time.Second),
		VersionCacheDir: t.TempDir(),
		NPMBaseURL:      srv.URL,
		Rules: []RegistryRule{{
			ID: "tool", Name: "Tool", Binary: "tool", VersionArgs: []string{"--version"},
			Upstream: "npm", Package: "tool",
		}},
		LookPathFunc: func(string) (string, bool) { return f.bin, true },
		RunFunc: func(context.Context, execx.Options, string, ...string) (execx.Result, error) {
			f.calls++
			if f.failOn[f.calls] {
				return execx.Result{ExitCode: -1}, errors.New("command timed out")
			}
			return execx.Result{Stdout: []byte("tool 1.0.0\n")}, nil
		},
	}
	return f
}

func (f *probeFixture) check(t *testing.T, noCache bool) model.Item {
	t.Helper()
	res := f.p.Check(context.Background(), Options{NoCache: noCache})
	if len(res.Items) != 1 {
		t.Fatalf("len(items) = %d, want 1", len(res.Items))
	}
	return res.Items[0]
}

func TestCLIVersionProbeCache(t *testing.T) {
	t.Run("a cached probe is not rerun", func(t *testing.T) {
		f := newProbeFixture(t)
		f.check(t, false)
		if it := f.check(t, false); it.CurrentVersion != "1.0.0" || it.Status != model.StatusOutdated {
			t.Fatalf("cached item: %+v", it)
		}
		if f.calls != 1 {
			t.Fatalf("probe ran %d times, want 1", f.calls)
		}
	})

	t.Run("a changed modification time invalidates the entry", func(t *testing.T) {
		f := newProbeFixture(t)
		f.check(t, false)
		later := time.Now().Add(time.Hour)
		if err := os.Chtimes(f.bin, later, later); err != nil {
			t.Fatal(err)
		}
		f.check(t, false)
		if f.calls != 2 {
			t.Fatalf("probe ran %d times, want 2", f.calls)
		}
	})

	t.Run("a changed size invalidates the entry", func(t *testing.T) {
		f := newProbeFixture(t)
		f.check(t, false)
		info, _ := os.Stat(f.bin)
		if err := os.WriteFile(f.bin, []byte("#!/bin/sh\necho upgraded\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(f.bin, info.ModTime(), info.ModTime())
		f.check(t, false)
		if f.calls != 2 {
			t.Fatalf("probe ran %d times, want 2", f.calls)
		}
	})

	t.Run("--no-cache neither reads nor writes the cache", func(t *testing.T) {
		f := newProbeFixture(t)
		f.check(t, true)
		f.check(t, false)
		f.check(t, true)
		if f.calls != 3 {
			t.Fatalf("probe ran %d times, want 3", f.calls)
		}
	})

	t.Run("a failed probe is never cached", func(t *testing.T) {
		f := newProbeFixture(t)
		f.failOn[1] = true
		if it := f.check(t, false); it.Status != model.StatusError {
			t.Fatalf("failed probe item: %+v", it)
		}
		f.check(t, false)
		f.check(t, false)
		if f.calls != 2 {
			t.Fatalf("probe ran %d times, want 2 (the failure must not be cached)", f.calls)
		}
	})
}
