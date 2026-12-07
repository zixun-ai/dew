package cache

import (
	"cmp"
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
	maxResponseBytes = 10 << 20
	DefaultTTL       = time.Hour // also used for the mas outdated cache
	maxAttempts      = 2
	userAgent        = "dew/0.1 (macOS; local-first update checker)"
)

type Entry struct {
	URL          string    `json:"url"`
	ETag         string    `json:"etag,omitempty"`
	LastModified string    `json:"last_modified,omitempty"`
	FetchedAt    time.Time `json:"fetched_at"`
	Body         []byte    `json:"body"`
}

type FetchResult struct {
	Body       []byte
	StatusCode int
	FromCache  bool
	Header     http.Header
	// Stale is set when the server could not be reached and Body is the last cached copy,
	// fetched at FetchedAt.
	Stale     bool
	FetchedAt time.Time
}

type Client struct {
	HTTP *http.Client
	Dir  string
	TTL  time.Duration // Freshness window before sending conditional ETag/Last-Modified validation; 0 disables TTL.
	// AttemptTimeout bounds each of the (at most two) network attempts. The default 0 lets the
	// first attempt use the caller's whole deadline: slow feeds are common, so cutting them short
	// turns a slow success into two failures. The retry then only helps fast failures (reset, 5xx).
	AttemptTimeout time.Duration
}

func DefaultDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(os.TempDir(), "dew-cache", "http")
	}
	return filepath.Join(home, "Library", "Caches", "dew", "http")
}

// New returns a cache client. timeout caps each HTTP exchange; pass 0 to leave the
// caller's context as the only deadline, so a lookup can use its whole budget.
func New(dir string, timeout time.Duration) *Client {
	return &Client{
		HTTP: &http.Client{Timeout: timeout, Transport: newHTTPTransport()},
		Dir:  cmp.Or(dir, DefaultDir()),
		TTL:  DefaultTTL,
	}
}

func newHTTPTransport() *http.Transport {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	caFile := strings.TrimSpace(os.Getenv("SSL_CERT_FILE"))
	if caFile == "" {
		return tr
	}
	pemData, err := os.ReadFile(caFile)
	if err != nil {
		return tr
	}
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
	return tr
}

func (c *Client) Get(ctx context.Context, rawURL string, headers map[string]string, noCache bool) (FetchResult, error) {
	var cached Entry
	var hasCached bool
	if !noCache {
		cached, hasCached = c.load(rawURL)
		if hasCached && c.TTL > 0 && !cached.FetchedAt.IsZero() {
			if age := time.Since(cached.FetchedAt); age >= 0 && age < c.TTL {
				return FetchResult{Body: cached.Body, StatusCode: http.StatusOK, FromCache: true}, nil
			}
		}
	}

	var r response
	var err error
	for attempt := 1; ; attempt++ {
		r, err = c.fetchOnce(ctx, rawURL, headers, cached, hasCached)
		if !isTransient(r, err) || attempt >= maxAttempts || ctx.Err() != nil {
			break
		}
	}

	// A flaky or offline server should not turn a known answer into an error,
	// but a user cancellation (Ctrl-C) must still surface as one.
	if isTransient(r, err) && hasCached && !errors.Is(ctx.Err(), context.Canceled) {
		return FetchResult{Body: cached.Body, StatusCode: http.StatusOK, FromCache: true, Stale: true, FetchedAt: cached.FetchedAt}, nil
	}
	if err != nil {
		return FetchResult{StatusCode: r.status, Header: r.header}, err
	}

	if r.status == http.StatusNotModified && hasCached {
		cached.FetchedAt = time.Now().UTC()
		_ = c.save(rawURL, cached)
		return FetchResult{Body: cached.Body, StatusCode: http.StatusNotModified, FromCache: true, Header: r.header}, nil
	}

	if len(r.body) > maxResponseBytes {
		return FetchResult{StatusCode: r.status, Header: r.header}, errors.New("response exceeds 10 MiB limit")
	}

	if r.status >= 200 && r.status < 300 {
		if !noCache {
			_ = c.save(rawURL, Entry{
				URL:          rawURL,
				ETag:         r.header.Get("ETag"),
				LastModified: r.header.Get("Last-Modified"),
				FetchedAt:    time.Now().UTC(),
				Body:         r.body,
			})
		}
		return FetchResult{Body: r.body, StatusCode: r.status, Header: r.header}, nil
	}

	return FetchResult{
		Body:       r.body,
		StatusCode: r.status,
		Header:     r.header,
	}, fmt.Errorf("http %d for %s", r.status, rawURL)
}

type response struct {
	status int
	header http.Header
	body   []byte
}

// isTransient reports failures worth one retry and a stale-cache fallback:
// network/timeout errors and 5xx responses. 4xx answers are definitive.
func isTransient(r response, err error) bool {
	return err != nil || r.status >= 500
}

func (c *Client) fetchOnce(
	ctx context.Context,
	rawURL string,
	headers map[string]string,
	cached Entry,
	hasCached bool,
) (response, error) {
	if c.AttemptTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.AttemptTimeout)
		defer cancel()
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return response{}, fmt.Errorf("build request: %w", err)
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
		return response{}, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return response{status: resp.StatusCode, header: resp.Header}, err
	}
	return response{status: resp.StatusCode, header: resp.Header, body: body}, nil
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
	if err := json.Unmarshal(data, &e); err != nil || e.URL != rawURL {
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
	tmp, err := os.CreateTemp(c.Dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, c.entryPath(rawURL))
}
