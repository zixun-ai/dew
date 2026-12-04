package cache

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestETagCache304AndNoCache(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.Header.Get("If-None-Match") == `"v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		_, _ = w.Write([]byte(`{"version":"1.0.0"}`))
	}))
	defer srv.Close()

	c := New(t.TempDir(), 5*time.Second)
	c.TTL = 0 // Force conditional ETag validation on every call.

	// 1st request populates cache.
	res1, err := c.Get(context.Background(), srv.URL, nil, false)
	if err != nil {
		t.Fatalf("first get: %v", err)
	}
	if res1.FromCache || string(res1.Body) != `{"version":"1.0.0"}` {
		t.Fatalf("unexpected first result: %+v", res1)
	}

	// 2nd request sends If-None-Match and receives 304 -> cached body reused.
	res2, err := c.Get(context.Background(), srv.URL, nil, false)
	if err != nil {
		t.Fatalf("second get: %v", err)
	}
	if !res2.FromCache || res2.StatusCode != http.StatusNotModified {
		t.Fatalf("expected cache hit 304, got %+v", res2)
	}
	if string(res2.Body) != `{"version":"1.0.0"}` {
		t.Fatalf("cached body mismatch: %q", string(res2.Body))
	}

	// 3rd request with noCache bypasses If-None-Match.
	res3, err := c.Get(context.Background(), srv.URL, nil, true)
	if err != nil {
		t.Fatalf("third get: %v", err)
	}
	if res3.FromCache || res3.StatusCode != http.StatusOK {
		t.Fatalf("expected fresh 200 on noCache, got %+v", res3)
	}
	if hits != 3 {
		t.Fatalf("expected 3 HTTP hits, got %d", hits)
	}
}

func TestCacheFreshTTLSkipsNetworkAndNoCacheBypasses(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	c := New(t.TempDir(), 5*time.Second)
	res1, err := c.Get(context.Background(), srv.URL, nil, false)
	if err != nil || res1.FromCache || hits != 1 {
		t.Fatalf("1st get: err=%v fromCache=%v hits=%d", err, res1.FromCache, hits)
	}
	res2, err := c.Get(context.Background(), srv.URL, nil, false)
	if err != nil || !res2.FromCache || hits != 1 {
		t.Fatalf("2nd get should hit local TTL cache with 0 network calls: err=%v fromCache=%v hits=%d", err, res2.FromCache, hits)
	}
	res3, err := c.Get(context.Background(), srv.URL, nil, true)
	if err != nil || res3.FromCache || hits != 2 {
		t.Fatalf("noCache must bypass TTL: err=%v fromCache=%v hits=%d", err, res3.FromCache, hits)
	}

	// Future FetchedAt (clock jumped backwards) must NOT bypass validation forever.
	if err := c.save(srv.URL, Entry{URL: srv.URL, FetchedAt: time.Now().UTC().Add(time.Hour), Body: []byte(`{"stale":true}`)}); err != nil {
		t.Fatal(err)
	}
	res4, err := c.Get(context.Background(), srv.URL, nil, false)
	if err != nil || res4.FromCache || hits != 3 {
		t.Fatalf("future FetchedAt must not be treated as fresh TTL hit: err=%v fromCache=%v hits=%d", err, res4.FromCache, hits)
	}
}

func TestRetriesOnceAfterServerError(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if hits == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`ok`))
	}))
	defer srv.Close()

	c := New(t.TempDir(), 5*time.Second)
	res, err := c.Get(context.Background(), srv.URL, nil, true)
	if err != nil || string(res.Body) != "ok" || hits != 2 {
		t.Fatalf("want success on 2nd attempt: err=%v body=%q hits=%d", err, res.Body, hits)
	}
}

func TestRetriesOnceAfterAttemptTimeout(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if hits == 1 {
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
			return
		}
		_, _ = w.Write([]byte(`ok`))
	}))
	defer srv.Close()

	c := New(t.TempDir(), 5*time.Second)
	c.AttemptTimeout = 100 * time.Millisecond
	res, err := c.Get(context.Background(), srv.URL, nil, true)
	if err != nil || string(res.Body) != "ok" || hits != 2 {
		t.Fatalf("want success after one timed-out attempt: err=%v body=%q hits=%d", err, res.Body, hits)
	}
}

func TestDoesNotRetryClientErrors(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	c := New(t.TempDir(), 5*time.Second)
	if _, err := c.Get(context.Background(), srv.URL, nil, true); err == nil || hits != 1 {
		t.Fatalf("404 must fail without retry: err=%v hits=%d", err, hits)
	}
}

func TestFallsBackToStaleCacheWhenUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`cached`))
	}))
	url := srv.URL

	c := New(t.TempDir(), 5*time.Second)
	c.TTL = 0
	if _, err := c.Get(context.Background(), url, nil, false); err != nil {
		t.Fatal(err)
	}
	srv.Close()

	res, err := c.Get(context.Background(), url, nil, false)
	if err != nil || !res.Stale || !res.FromCache || string(res.Body) != "cached" || res.FetchedAt.IsZero() {
		t.Fatalf("want stale cached body: err=%v res=%+v", err, res)
	}

	if _, err := c.Get(context.Background(), url, nil, true); err == nil {
		t.Fatal("--no-cache must not fall back to the stale cache")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.Get(ctx, url, nil, false); err == nil {
		t.Fatal("a canceled context (Ctrl-C) must not be masked by the stale cache")
	}
}

// With timeout 0 the caller's context must be the only deadline: a client-level
// timeout shorter than the provider's lookup budget cut slow feeds off early and
// left the retry too little time to succeed.
func TestNewWithZeroTimeoutUsesCallerDeadline(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		time.Sleep(300 * time.Millisecond)
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	c := New(t.TempDir(), 0)
	if c.HTTP.Timeout != 0 {
		t.Fatalf("HTTP.Timeout = %v, want 0 so the context bounds the request", c.HTTP.Timeout)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	res, err := c.Get(ctx, srv.URL, nil, true)
	if err != nil || string(res.Body) != "ok" || hits != 1 {
		t.Fatalf("slow response within the deadline: body=%q err=%v hits=%d", res.Body, err, hits)
	}
}
