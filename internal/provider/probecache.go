package provider

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

// cliProbeCache remembers each CLI's `--version` output. An entry stays valid only while
// the resolved binary keeps the same size and modification time, so an upgrade, which
// rewrites the file, always triggers a fresh probe. Cold starts of Node-based CLIs can
// take seconds; the cache turns repeat checks into a stat call.
type cliProbeCache struct {
	path  string
	mu    sync.Mutex
	old   map[string]probeEntry
	next  map[string]probeEntry
	dirty bool
}

type probeEntry struct {
	Size        int64  `json:"size"`
	ModTimeNano int64  `json:"mod_time_unix_nano"`
	Output      string `json:"output"`
}

// loadCLIProbeCache returns nil, which disables caching, when dir is empty or for --no-cache.
func loadCLIProbeCache(dir string, noCache bool) *cliProbeCache {
	if dir == "" || noCache {
		return nil
	}
	c := &cliProbeCache{path: filepath.Join(dir, "cli-versions.json"), next: map[string]probeEntry{}}
	if data, err := os.ReadFile(c.path); err == nil {
		_ = json.Unmarshal(data, &c.old)
	}
	return c
}

func statProbeKey(bin string) (size, modTimeNano int64, ok bool) {
	fi, err := os.Stat(bin)
	if err != nil {
		return 0, 0, false
	}
	return fi.Size(), fi.ModTime().UnixNano(), true
}

// lookup returns the cached output for bin when the file is unchanged.
func (c *cliProbeCache) lookup(bin string) (string, bool) {
	if c == nil {
		return "", false
	}
	size, mod, ok := statProbeKey(bin)
	if !ok {
		return "", false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, found := c.old[bin]
	if !found || e.Size != size || e.ModTimeNano != mod {
		return "", false
	}
	c.next[bin] = e
	return e.Output, true
}

// store records the output of a successful probe; callers never store failures.
func (c *cliProbeCache) store(bin, output string) {
	if c == nil {
		return
	}
	size, mod, ok := statProbeKey(bin)
	if !ok {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.next[bin] = probeEntry{Size: size, ModTimeNano: mod, Output: output}
	c.dirty = true
}

// save keeps only the entries used in this run, which drops CLIs that were removed.
func (c *cliProbeCache) save() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.dirty && len(c.next) == len(c.old) {
		return
	}
	if data, err := json.Marshal(c.next); err == nil {
		_ = writeFileAtomic(c.path, data)
	}
}

// writeFileAtomic writes data through a temp file and rename, so readers never see
// a partial file.
func writeFileAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if werr == nil && cerr == nil {
		werr = os.Rename(tmp.Name(), path)
	}
	if werr != nil || cerr != nil {
		_ = os.Remove(tmp.Name())
		if werr != nil {
			return werr
		}
		return cerr
	}
	return nil
}
