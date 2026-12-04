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
