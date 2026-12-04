package cache

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	maxResponseBytes = 10 << 20 // 10 MiB safety cap for feeds/API responses
	userAgent        = "dew/0.1 (macOS; local-first update checker)"
)

// Entry stores conditional HTTP cache metadata and body on disk.
type Entry struct {
	URL          string    `json:"url"`
	ETag         string    `json:"etag,omitempty"`
	LastModified string    `json:"last_modified,omitempty"`
	FetchedAt    time.Time `json:"fetched_at"`
	Body         []byte    `json:"body"`
}

// FetchResult describes the result of a cached HTTP GET.
type FetchResult struct {
	Body       []byte
	StatusCode int
	FromCache  bool
	Header     http.Header
}

// Client wraps net/http with local ETag / Last-Modified caching.
type Client struct {
	HTTP *http.Client
	Dir  string
}

// DefaultDir returns ~/Library/Caches/dew/http.
func DefaultDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(os.TempDir(), "dew-cache", "http")
	}
	return filepath.Join(home, "Library", "Caches", "dew", "http")
}

// New creates a cache-aware HTTP client.
func New(dir string, timeout time.Duration) *Client {
	if dir == "" {
		dir = DefaultDir()
	}
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	return &Client{
		HTTP: &http.Client{
			Timeout:   timeout,
			Transport: newHTTPTransport(),
		},
		Dir: dir,
	}
}

func newHTTPTransport() *http.Transport {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if caFile := strings.TrimSpace(os.Getenv("SSL_CERT_FILE")); caFile != "" {
		if pemData, err := os.ReadFile(caFile); err == nil {
			pool, err := x509.SystemCertPool()
			if err != nil || pool == nil {
				pool = x509.NewCertPool()
			}
			if pool.AppendCertsFromPEM(pemData) {
				if tr.TLSClientConfig == nil {
					tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
				}
				tr.TLSClientConfig.RootCAs = pool
			}
		}
	}
	return tr
}

// Get fetches rawURL using ETag / Last-Modified conditional requests unless noCache is true.
func (c *Client) Get(ctx context.Context, rawURL string, headers map[string]string, noCache bool) (FetchResult, error) {
	var cached Entry
	hasCached := false
	if !noCache {
		if e, ok := c.load(rawURL); ok {
			cached = e
			hasCached = true
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return FetchResult{}, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("User-Agent", userAgent)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if hasCached {
		if cached.ETag != "" {
			req.Header.Set("If-None-Match", cached.ETag)
		}
		if cached.LastModified != "" {
			req.Header.Set("If-Modified-Since", cached.LastModified)
		}
	}

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return FetchResult{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotModified && hasCached {
		cached.FetchedAt = time.Now().UTC()
		_ = c.save(rawURL, cached)
		return FetchResult{
			Body:       cached.Body,
			StatusCode: http.StatusNotModified,
			FromCache:  true,
			Header:     resp.Header,
		}, nil
	}

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if readErr != nil {
		return FetchResult{StatusCode: resp.StatusCode, Header: resp.Header}, readErr
	}
	if len(body) > maxResponseBytes {
		return FetchResult{StatusCode: resp.StatusCode, Header: resp.Header}, errors.New("response exceeds 10 MiB limit")
	}

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if !noCache {
			_ = c.save(rawURL, Entry{
				URL:          rawURL,
				ETag:         resp.Header.Get("ETag"),
				LastModified: resp.Header.Get("Last-Modified"),
				FetchedAt:    time.Now().UTC(),
				Body:         body,
			})
		}
		return FetchResult{
			Body:       body,
			StatusCode: resp.StatusCode,
			FromCache:  false,
			Header:     resp.Header,
		}, nil
	}

	return FetchResult{
		Body:       body,
		StatusCode: resp.StatusCode,
		Header:     resp.Header,
	}, fmt.Errorf("http %d for %s", resp.StatusCode, rawURL)
}

func (c *Client) entryPath(rawURL string) string {
	sum := sha256.Sum256([]byte(rawURL))
	return filepath.Join(c.Dir, hex.EncodeToString(sum[:])+".json")
}

func (c *Client) load(rawURL string) (Entry, bool) {
	data, err := os.ReadFile(c.entryPath(rawURL))
	if err != nil {
		return Entry{}, false
	}
	var e Entry
	if err := json.Unmarshal(data, &e); err != nil {
		return Entry{}, false
	}
	if e.URL != rawURL {
		return Entry{}, false
	}
	return e, true
}

func (c *Client) save(rawURL string, e Entry) error {
	if err := os.MkdirAll(c.Dir, 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	target := c.entryPath(rawURL)
	tmp, err := os.CreateTemp(c.Dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, target)
}
