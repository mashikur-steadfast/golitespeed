# GoLiteSpeed

A high-performance, LiteSpeed-compatible web server written in Go, featuring a `fasthttp` HTTP/1.1 fast path, HTTP/2 and HTTP/3 (QUIC), native LSAPI v1 PHP execution with supervised `lsphp` workers (`suEXEC`), lock-free in-memory & disk page caching, `.htaccess` rewrite/LSCache compatibility, security hardening, and a built-in Admin API + Vue 3 dashboard.

## Features

- **High-Throughput HTTP Engine**
  - **`fasthttp` HTTP/1.1 Fast Path:** Zero-allocation cache hits, direct `fasthttp` -> LSAPI execution (skipping `net/http` adaptation), and pre-compressed gzip cache variants.
  - **TLS, HTTP/2 & HTTP/3 (QUIC):** Built-in HTTPS/HTTP2 support and `quic-go` HTTP/3 listener support.
- **Native LSAPI v1 & `lsphp` Process Supervisor**
  - **Binary LSAPI Protocol:** Persistent Unix/TCP socket pools sized to worker capacity, `writev` request + body transmission, buffered response frame parsing, and `LSAPI_ACCEPT_NOTIFY=1` support.
  - **Process Supervisor & `suEXEC`:** Automatically spawns, monitors, and restarts per-PHP-version (`8.2`, `8.3`, `8.4`, etc.) `lsphp` worker groups under configurable Linux `UID`/`GID` (`nobody` `65534:65534` by default when running as `root`).
  - **Script Stat Caching:** Short-TTL stat caching on `.php` entrypoints to avoid repeated `os.Stat` syscalls on hot paths.
- **LSCache-Compatible Page Cache**
  - **Lock-Free Memory Hits & Disk Storage:** Sharded/atomic in-memory lookup with `X-GoLiteSpeed-Cache` (`hit`/`miss`) headers and optional disk persistence.
  - **Bounded Memory (LRU Eviction):** Configurable `max_size` (e.g. `256MB`) with LRU eviction and `ttl_seconds`.
  - **Pre-Compressed Gzip Variants:** Caches gzip-compressed bodies within the `max_size` budget to avoid re-compressing on every cache hit.
  - **Cookie & Header Bypass:** Respects `bypass_cookies` (e.g. `wordpress_logged_in_`, `woocommerce_cart_hash`, `PHPSESSID`) and `X-LiteSpeed-Cache-Control` / `X-GoLiteSpeed-Cache-Control` (`no-cache`, `private`).
- **Apache `.htaccess` & Rewrite Compatibility**
  - Parses `.htaccess` `RewriteEngine`, `RewriteCond`, `RewriteRule` (including WordPress/Laravel front-controller fallbacks), and LSCache directives.
- **Security & Resource Hardening**
  - **IP ACL & Rate Limiting:** Configurable IP allow/deny lists and token-bucket rate limiting (`internal/security`).
  - **cgroups v2 Resource Limits:** Linux cgroup v2 CPU/memory enforcement support.
  - **Authenticated Admin API & Dashboard:** HMAC-authenticated Admin API (`:7080` / `:7081`) with live metrics, virtual host management, cache purge, and a Vue 3 + Vite + Tailwind UI in `admin/dashboard`.

## Benchmark (4 vCPU / 4 GiB RAM Container)

Isolated head-to-head comparison on identical `4 vCPU` (`cpu.max = 400000 100000`), `4.0 GiB RAM` Linux containers (`lsphp83` without OPcache):

### Cached (`ab -n 50000 -c 50 -k`)

| Workload | GoLiteSpeed | OpenLiteSpeed 1.9.5 (LSCache) | Speedup |
| :--- | :--- | :--- | :--- |
| **Raw PHP** (`/raw.php`) | **408,937.74 req/sec** (`0.122 ms`) | 270,553.99 req/sec (`0.185 ms`) | **+51.1% faster** |
| **WordPress** (`/wp-admin/install.php`) | **367,414.72 req/sec** (`0.136 ms`) | 211,069.32 req/sec (`0.237 ms`) | **+74.1% faster** |
| **Laravel 13** (`/index.php`) | **145,471.05 req/sec** (`0.344 ms`) | 21,945.56 req/sec (`2.278 ms`) | **~6.6x faster** |

### Non-Cached (Dynamic PHP via `lsphp83`, No OPcache)

| Workload (`ab` params) | GoLiteSpeed | OpenLiteSpeed 1.9.5 | Result |
| :--- | :--- | :--- | :--- |
| **Raw PHP** (`-n 5000 -c 8 -k`) | **29,801.46 req/sec** (`0.268 ms`) | 14,121.14 req/sec (`0.567 ms`) | **~2.1x faster** |
| **Raw PHP** (`-n 5000 -c 16 -k`) | **13,980.23 req/sec** (`1.144 ms`, 0 failed) | 831.39 req/sec (7 failed, LSAPI deadlock) | **Stable, 0 errors** |
| **Laravel 13** (`-n 100 -c 1 -k`) | **19.41 req/sec** (`51.512 ms`) | 19.24 req/sec (`51.986 ms`) | **+0.9% faster** |
| **Laravel 13** (`-n 500 -c 8 -k`) | **45.60 req/sec** (`175.445 ms`) | 41.55 req/sec (`192.546 ms`) | **+9.7% faster** |
| **WordPress** (`-n 30 -c 1 -k`) | **7.02 req/sec** (`142.520 ms`) | 6.90 req/sec (`144.871 ms`) | **+1.7% faster** |
| **WordPress** (`-n 200 -c 8 -k`) | 11.34 req/sec (`705.289 ms`) | **11.92 req/sec** (`671.003 ms`) | Parity (~4.9% diff) |

## Quick Start

### Prerequisites
- Go `1.25+` (built/tested with Go `1.27.4`)
- Node.js `20+` (for building the Admin Dashboard)
- `lsphp` (e.g. `lsphp83`) for PHP workloads

### Build & Run

```bash
# 1. Build the Admin Dashboard (optional, if admin.enabled is true)
cd admin/dashboard
npm install
npm run build
cd ../..

# 2. Build GoLiteSpeed
go build -ldflags="-s -w" -o bin/golitespeed ./cmd/golitespeed

# 3. Run with config
./bin/golitespeed -config configs/golitespeed.yaml
```

### Run Tests & Benchmarks

```bash
go test -race ./...
go test -bench=. -benchmem ./internal/server ./internal/cache ./internal/lsapi
```

## Project Structure

```text
.
├── admin/
│   ├── api/          # Admin HTTP API
│   ├── auth/         # HMAC token authentication
│   └── dashboard/    # Vue 3 + Vite + Tailwind admin UI
├── cmd/golitespeed/  # Main server entrypoint
├── configs/          # Sample YAML configuration
└── internal/
    ├── cache/        # Memory + disk page cache with LRU eviction
    ├── compression/  # Gzip pooling & helpers
    ├── config/       # YAML config loader & defaults
    ├── logging/      # Structured slog & ring access logger
    ├── lsapi/        # LSAPI v1 client, fasthttp bridge & lsphp supervisor (suEXEC)
    ├── metrics/      # Sharded request, cache, and PHP metrics
    ├── php/          # PHP backend interfaces
    ├── rewrite/      # .htaccess parser & rewrite engine
    ├── security/     # IP allow/deny, rate limiting, cgroups v2
    ├── server/       # fasthttp, net/http (TLS/HTTP2), and HTTP/3 (QUIC) servers
    ├── static/       # Static file serving & path resolution
    └── vhost/        # Virtual host manager
```
