---
name: verify-dew
description: End-to-end verification skill for Dew on macOS. Builds the single Go binary, verifies AGENTS.md invariants, runs live check/doctor/dry-run commands on real /Applications, proves --dry-run has zero side effects, and audits all outbound network hosts via a local logging proxy.
---

# Verify Dew

Run this checklist from the Dew repository root on macOS before merging or releasing changes. Stop and report immediately if any step fails.

## 1. Static Invariants, Tests, and Single-Binary Build

```bash
# 1) Standard library only (zero require directives in go.mod)
! grep -E '^\s*require\b' go.mod

# 2) Subprocesses strictly isolated to internal/execx
test "$(grep -rn '"os/exec"' cmd/ internal/ | wc -l | tr -d ' ')" = "1"
grep -q 'internal/execx/execx.go' <(grep -rn '"os/exec"' cmd/ internal/)

# 3) Non-test Go LOC <= 6,000 hard cap (soft target 5,200; never compress code to hit LOC)
PROD_LOC=$(find cmd internal -name '*.go' ! -name '*_test.go' | xargs wc -l | awk 'END{print $1}')
echo "prod_loc=${PROD_LOC} (soft_target=5200 hard_cap=6000)"
test "${PROD_LOC}" -le 6000
test -z "$(awk 'length($0) > 140 {print FILENAME ":" FNR}' $(find cmd internal -name '*.go' ! -name '*_test.go' | sort))"

# 4) Vet, race tests, and single-binary build
go vet ./...
go test -race -count=1 ./...
CGO_ENABLED=0 go build -o ./dew ./cmd/dew
file ./dew
```

## 2. Live macOS Commands (`check`, `check --json`, `doctor`)

```bash
# Default table output (folded dependency formulae, zero stderr when piped)
./dew check > /tmp/dew-check.out 2> /tmp/dew-check.err
test ! -s /tmp/dew-check.err

# Expanded dependency formulae
./dew check --deps > /tmp/dew-check-deps.out 2> /tmp/dew-check-deps.err
test ! -s /tmp/dew-check-deps.err

# Stable JSON contract (schema_version == 1, zero stderr, zero duplicate IDs)
./dew check --json > /tmp/dew-check.json 2> /tmp/dew-check-json.err
test ! -s /tmp/dew-check-json.err
python3 - <<'PY'
import json
d = json.load(open("/tmp/dew-check.json"))
assert d["schema_version"] == 1, d["schema_version"]
ids = [i["id"] for i in d["items"]]
assert len(ids) == len(set(ids)), "duplicate item IDs detected"
assert d["summary"]["scanned"] == len(d["items"])
print("JSON OK:", d["summary"])
PY

# Diagnostics report
./dew doctor > /tmp/dew-doctor.out 2> /tmp/dew-doctor.err
grep -q "Dew Doctor" /tmp/dew-doctor.out
grep -q "Applications Coverage" /tmp/dew-doctor.out
```

## 3. Prove `dew up --all --dry-run` Has Zero Side Effects

Capture filesystem and package-manager state before and after `./dew up --all --dry-run`, then assert exact equality.

```bash
python3 - <<'PY'
import hashlib, os, subprocess

def snapshot():
    def dir_state(root):
        if not os.path.isdir(root):
            return []
        out = []
        for name in sorted(os.listdir(root)):
            p = os.path.join(root, name)
            st = os.lstat(p)
            out.append((p, st.st_mtime_ns, st.st_size))
        return out
    apps = dir_state("/Applications") + dir_state(os.path.expanduser("~/Applications"))
    cellar = dir_state("/opt/homebrew/Cellar") + dir_state("/usr/local/Cellar")
    caskroom = dir_state("/opt/homebrew/Caskroom") + dir_state("/usr/local/Caskroom")
    cfg_path = os.path.expanduser("~/.config/dew/config.toml")
    cfg = open(cfg_path, "rb").read() if os.path.exists(cfg_path) else None
    return (apps, cellar, caskroom, cfg)

before = snapshot()
res = subprocess.run(["./dew", "up", "--all", "--dry-run"], capture_output=True, text=True)
assert res.returncode == 0, f"dry-run exited {res.returncode}: {res.stderr}"
assert "Dry run complete — no changes were made." in res.stdout or "Nothing to upgrade." in res.stdout
after = snapshot()

assert before[0] == after[0], "/Applications or ~/Applications changed during --dry-run!"
assert before[1] == after[1], "Homebrew Cellar changed during --dry-run!"
assert before[2] == after[2], "Homebrew Caskroom changed during --dry-run!"
assert before[3] == after[3], "~/.config/dew/config.toml changed during --dry-run!"
print("DRY-RUN ZERO SIDE EFFECTS VERIFIED")
PY
```

## 4. Network Audit (Zero Unauthorized Outbound Requests)

Run `./dew check --no-cache` and `./dew doctor` through a local CONNECT-logging proxy (chaining to any existing `HTTPS_PROXY` if set) and assert every contacted host is strictly within the allowed policy:
- `api.github.com`
- `registry.npmjs.org`
- Hosts declared in local `/Applications/*.app` + `~/Applications/*.app` `SUFeedURL` (or direct redirect targets of those feeds, e.g., `github.com` / `raw.githubusercontent.com` / app vendor CDNs)

```bash
python3 - <<'PY'
import os, plistlib, select, socket, subprocess, threading, urllib.parse

# Collect allowed SUFeedURL hosts from local .app bundles
allowed_hosts = {"api.github.com", "registry.npmjs.org"}
su_hosts = set()
for d in ["/Applications", os.path.expanduser("~/Applications")]:
    if not os.path.isdir(d):
        continue
    for e in os.listdir(d):
        if not e.endswith(".app"):
            continue
        p = os.path.join(d, e, "Contents", "Info.plist")
        if not os.path.exists(p):
            continue
        try:
            data = plistlib.load(open(p, "rb"))
            feed = (data.get("SUFeedURL") or "").strip()
            if feed:
                h = urllib.parse.urlparse(feed).hostname
                if h:
                    su_hosts.add(h.lower())
        except Exception:
            pass
allowed_hosts |= su_hosts

upstream_proxy = os.environ.get("HTTPS_PROXY") or os.environ.get("https_proxy") or ""
up_parsed = urllib.parse.urlparse(upstream_proxy) if upstream_proxy else None
logged = []
lock = threading.Lock()

def pipe(a, b):
    try:
        while True:
            r, _, _ = select.select([a, b], [], [], 10)
            if not r:
                break
            for s in r:
                data = s.recv(16384)
                if not data:
                    return
                (b if s is a else a).sendall(data)
    except Exception:
        pass
    finally:
        a.close()
        b.close()

def handle(client):
    try:
        req = b""
        while b"\r\n\r\n" not in req and len(req) < 65536:
            chunk = client.recv(4096)
            if not chunk:
                client.close()
                return
            req += chunk
        first_line = req.split(b"\r\n", 1)[0].decode("latin1")
        parts = first_line.split()
        if len(parts) < 2:
            client.close()
            return
        method, target = parts[0], parts[1]
        if method.upper() == "CONNECT":
            host, _, port_s = target.partition(":")
            port = int(port_s or 443)
            with lock:
                logged.append((method, host.lower(), port))
            if up_parsed and up_parsed.hostname:
                remote = socket.create_connection((up_parsed.hostname, up_parsed.port or 80), timeout=10)
                remote.sendall(req)
                pipe(client, remote)
            else:
                remote = socket.create_connection((host, port), timeout=10)
                client.sendall(b"HTTP/1.1 200 Connection Established\r\n\r\n")
                pipe(client, remote)
        else:
            u = urllib.parse.urlparse(target)
            with lock:
                logged.append((method, (u.hostname or "").lower(), u.port or 80))
            client.close()
    except Exception:
        client.close()

srv = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
srv.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
srv.bind(("127.0.0.1", 0))
port = srv.getsockname()[1]
srv.listen(32)
stop = threading.Event()

def serve():
    srv.settimeout(0.2)
    while not stop.is_set():
        try:
            c, _ = srv.accept()
            threading.Thread(target=handle, args=(c,), daemon=True).start()
        except socket.timeout:
            pass
        except OSError:
            break

t = threading.Thread(target=serve, daemon=True)
t.start()

env = dict(os.environ)
proxy_url = f"http://127.0.0.1:{port}"
env["HTTP_PROXY"] = env["http_proxy"] = proxy_url
env["HTTPS_PROXY"] = env["https_proxy"] = proxy_url

try:
    subprocess.run(["./dew", "check", "--no-cache", "--json"], env=env, capture_output=True, check=True)
    subprocess.run(["./dew", "doctor"], env=env, capture_output=True, check=True)
finally:
    stop.set()
    srv.close()
    t.join(timeout=2)

seen_hosts = sorted({h for _, h, _ in logged})
su_base_domains = {".".join(h.split(".")[-2:]) for h in su_hosts if "." in h}
def is_allowed(h):
    if h in allowed_hosts:
        return True
    # Allow same-registrable-domain redirects of an app's declared SUFeedURL (e.g. blob.superlogical.com -> dl.superlogical.com)
    parts = h.split(".")
    return len(parts) >= 2 and ".".join(parts[-2:]) in su_base_domains

unexpected = [h for h in seen_hosts if not is_allowed(h)]
print("Contacted hosts:", seen_hosts)
print("Unexpected hosts:", unexpected)
for h in seen_hosts:
    for bad in ("analytics.", "sentry", "posthog", "segment", "amplitude", "mixpanel", "google-analytics", "telemetry", "datadog"):
        assert bad not in h, f"FORBIDDEN TELEMETRY HOST: {h}"
assert len(unexpected) == 0, f"Unexpected outbound hosts: {unexpected}"
print("NETWORK AUDIT PASSED (0 unauthorized hosts)")
PY
```

## 5. Clean Up Temporary Files

```bash
rm -f /tmp/dew-check.out /tmp/dew-check.err /tmp/dew-check-deps.out /tmp/dew-check-deps.err \
      /tmp/dew-check.json /tmp/dew-check-json.err /tmp/dew-doctor.out /tmp/dew-doctor.err
```
