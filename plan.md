GoLiteSpeed — Complete Development Plan

Project: GoLiteSpeed
Language: Go (Golang)
PHP Integration: PHP-FPM / FastCGI
Target: Linux web hosting and high-performance web server
Goal: Build an OpenLiteSpeed alternative using Go.

1. Project Vision

Build a modern, high-performance web server capable of competing with:

OpenLiteSpeed
Nginx
Apache

The server should support PHP websites, WordPress, WooCommerce, Laravel, Drupal and other popular web applications.

Core Objectives
High performance and low memory consumption.
Native PHP-FPM integration.
Apache .htaccess compatibility.
Multiple PHP versions.
Virtual hosting.
Built-in page caching.
HTTP/1.1, HTTP/2 and HTTP/3.
SSL certificate management.
Modern administration dashboard.
Secure multi-tenant hosting.
Simple installation and configuration.
2. System Architecture

The application will have three independent layers.

Layer 1: Server Core

Responsible for handling incoming traffic.

Components:

HTTP server
HTTPS and TLS
HTTP/2
HTTP/3
Connection manager
Request router
Virtual host manager
Static file server
Request processing pipeline
Layer 2: Hosting Engine

Responsible for website execution and hosting functionality.

Components:

PHP-FPM manager (per-tenant ondemand pools)
FastCGI client
LSAPI client & lsphp spawner (optional Phase 8+)
Rewrite engine
.htaccess parser (in-memory compiled + live reload)
Cache engine
Compression engine
Security engine
Reverse proxy
Load balancing
Per-domain configuration
Layer 3: Management Platform

Responsible for server administration.

Components:

REST API
Web dashboard
Domain management
PHP version management
SSL management
Cache management
Server monitoring
Log viewer
Configuration editor
Backup and restore
3. Complete Feature List
3.1 Core Web Server
HTTP/1.1
HTTPS
HTTP/2
HTTP/3 and QUIC
Keep-alive connections
Connection timeouts
Graceful shutdown
Graceful configuration reload
IPv4 support
IPv6 support
Request size limits
Connection limits
Configurable timeouts
3.2 PHP Integration

PHP support will use an abstracted backend interface (`PHPBackend`), starting with FastCGI/PHP-FPM and optionally adding LSAPI (`lsphp`) for zero-reload worker spawning.

Default Backend (Phase 2–3): PHP-FPM / FastCGI
- Unix socket support
- TCP socket support
- FastCGI connection pooling & persistent connections
- Multiple PHP versions (one php-fpm master per PHP version)
- Per-domain/per-tenant PHP-FPM pools (`pm = ondemand` to minimize idle RAM)
- Per-tenant Linux UID/GID process isolation
- PHP execution timeouts
- PHP environment variables
- Request and response buffering
- PHP error logging
- OPcache compatibility
- PHP-FPM health monitoring
- PHP configuration management

Optional Shared-Hosting Backend (Phase 8+): LSAPI (`lsphp`)
- Pure-Go LSAPI binary protocol client (`internal/lsapi`)
- On-demand `lsphp` worker spawning with UID/GID isolation
- Zero-reload domain additions and PHP version switching
3.3 Virtual Hosting
Multiple domains
Domain aliases
Wildcard domains
Multiple document roots
Default virtual host
Per-domain access logs
Per-domain error logs
Per-domain PHP versions
Per-domain resource limits (cgroups v2 / systemd slices: CPU, RAM, I/O)
Site isolation (dedicated Linux UID/GID per tenant)
Domain configuration reload (zero-downtime atomic reload)
3.4 Apache Compatibility

Implement common Apache rewrite functionality with an in-memory compiled rule cache and live file-watcher reload (avoiding per-request disk parsing and OpenLiteSpeed's manual-reload limitation).

.htaccess discovery and live auto-reload (`fsnotify` / mtime invalidation)
In-memory compiled rule cache
RewriteEngine
RewriteRule
RewriteCond
Redirect rules
Directory index
Custom error documents
Access control
Per-directory configuration
Common WordPress rewrite rules
Laravel rewrite support

Full Apache compatibility is a long-term objective. Maintain a documented compatibility matrix.

3.5 Cache Engine

Implement a dedicated caching subsystem.

Full-page cache (per-tenant isolated storage)
In-memory cache
Disk cache
Cache expiration
Cache purge
Cache tags (response-header driven, LSCache-style)
URL-based invalidation
Cookie-based cache bypass
Query-string cache rules
Cache-control headers
WordPress cache compatibility
WooCommerce cache exclusions
Cache statistics
3.6 Security Engine
TLS certificate management
IP allow/deny lists
Rate limiting
Connection limits
Request size restrictions
Security headers
Directory traversal protection
Symlink policies
Host-header validation
Administrative authentication
Audit logs
Tenant isolation
Safe configuration reloads
3.7 Performance Engine
Efficient static file serving
FastCGI/LSAPI connection reuse
Memory-efficient buffering (`sync.Pool` buffer reuse to minimize GC pressure)
Response compression
Gzip support
Brotli support
Bounded worker queues
Backpressure management
Cache optimization
CPU and memory profiling
Performance monitoring
3.8 Reverse Proxy
HTTP upstream connections
HTTPS upstream connections
Reverse proxy configuration
Load balancing
Health checks
Upstream connection pooling
WebSocket proxying
Proxy timeouts
3.9 Admin Dashboard

The dashboard will provide:

Server overview
CPU usage
Memory usage
Network usage
Active connections
Request statistics
Domain management
PHP version management
PHP-FPM pool management
SSL certificate management
Cache management
Rewrite configuration
Access logs
Error logs
Service management
Configuration validation
Backup and restore
4. Technology Stack
Component	Technology
Main language	Go
HTTP server	net/http
TLS	crypto/tls
HTTP/2	Go HTTP/2
HTTP/3	quic-go
PHP integration	FastCGI
Configuration	YAML
Logging	Go slog
Metrics	Prometheus
CLI	Cobra
Dashboard	Vue 3 + TypeScript + Tailwind CSS + shadcn-vue
Database	SQLite initially
Testing	Go testing
Deployment	Linux systemd

Keep the core server lightweight and minimize unnecessary dependencies.

5. Project Directory Structure
text
golitespeed/
│
├── cmd/
│   ├── golitespeed/
│   │   └── main.go
│   └── gslctl/
│       └── main.go
│
├── internal/
│   ├── server/
│   ├── listener/
│   ├── protocol/
│   ├── tls/
│   ├── router/
│   ├── vhost/
│   ├── static/
│   ├── fastcgi/
│   ├── lsapi/
│   ├── php/
│   ├── rewrite/
│   ├── cache/
│   ├── compression/
│   ├── security/
│   ├── proxy/
│   ├── logging/
│   ├── metrics/
│   └── config/
│
├── admin/
│   ├── api/
│   ├── auth/
│   └── dashboard/
│
├── cli/
├── configs/
├── deployments/
├── scripts/
├── tests/
│   ├── integration/
│   ├── performance/
│   └── compatibility/
│
├── docs/
├── go.mod
└── README.md

6. Configuration Design

Example configuration:

yaml
server:
  name: GoLiteSpeed
  listen:
    - ":80"
    - ":443"

  protocols:
    http1: true
    http2: true
    http3: false

  tls:
    enabled: true

php:
  enabled: true
  handler: fastcgi
  default_version: "8.3"

  versions:
    "8.2":
      socket: "/run/php/php8.2-fpm.sock"

    "8.3":
      socket: "/run/php/php8.3-fpm.sock"

    "8.4":
      socket: "/run/php/php8.4-fpm.sock"

cache:
  enabled: true
  storage: disk
  directory: "/var/cache/golitespeed"
  max_size: "1GB"

compression:
  gzip: true
  brotli: true

logging:
  level: info
  access_log: "/var/log/golitespeed/access.log"
  error_log: "/var/log/golitespeed/error.log"

7. Development Roadmap
Phase 1 — Core Server

Estimated: 1–2 weeks.

Initialize Go project.
Create project architecture.
Implement configuration loader.
Build HTTP listener.
Build HTTPS listener.
Implement static file serving.
Implement virtual host routing.
Implement access and error logging.

Milestone: Serve multiple static websites.

Phase 2 — PHP Integration

Estimated: 1–2 weeks.

Implement FastCGI client.
Connect PHP-FPM through Unix sockets.
Support TCP connections.
Implement PHP request handling.
Implement response handling.
Implement connection pooling.
Add PHP execution timeouts.
Test with real PHP applications.

Milestone: Execute PHP applications successfully.

Phase 3 — Hosting Features

Estimated: 2–3 weeks.

Domain management.
Multiple document roots.
Multiple PHP versions.
Per-domain PHP-FPM pools (`pm = ondemand`, per-tenant Linux UID/GID).
cgroups v2 / systemd slice resource limits per tenant.
Rewrite engine with in-memory compiled `.htaccess` cache and live auto-reload.
Custom error pages.

Milestone: Host multiple PHP websites.

Phase 4 — Cache Engine

Estimated: 2–3 weeks.

Memory cache.
Disk cache.
Full-page caching.
Cache invalidation.
Cache expiration.
Cookie-based bypass.
WordPress cache compatibility.

Milestone: Deliver cached PHP responses safely.

Phase 5 — Security

Estimated: 2 weeks.

Rate limiting.
IP access control.
Request limits.
TLS management.
Security headers.
Tenant isolation.
Administrative authentication.
Audit logging.

Milestone: Security-hardened hosting server.

Phase 6 — Admin API and Dashboard

Estimated: 3–4 weeks.

REST API.
Authentication.
Domain management.
PHP management.
SSL management.
Cache management.
Server monitoring.
Log viewer.
Configuration editor.

Milestone: Complete server administration interface.

Phase 7 — Performance Optimization

Estimated: 2–3 weeks.

Static file benchmarks.
PHP benchmarks.
Connection optimization.
Memory profiling.
CPU profiling.
Cache optimization.
Concurrency testing.

Milestone: Performance-tested release candidate.

Phase 8 — Advanced Protocols

Estimated: 2–3 weeks.

HTTP/3.
QUIC.
Optional LSAPI (`lsphp`) backend for zero-reload worker spawning.
Advanced reverse proxy.
Load balancing.
WebSocket support.
Advanced monitoring.

Milestone: Feature-complete advanced server.

Phase 9 — Production Release

Estimated: 2–3 weeks.

Security audit.
Integration testing.
Compatibility testing.
Installation scripts.
Debian packages.
Ubuntu packages.
systemd integration.
Documentation.
Upgrade and rollback system.

Milestone: GoLiteSpeed 1.0.

Estimated initial development: approximately 19–27 weeks for a focused small team, with parallel work possible.

8. Benchmarking Strategy

Compare GoLiteSpeed against:

OpenLiteSpeed
Nginx
Apache

Benchmark scenarios:

Test	Measurement
Static files	Requests per second
Small PHP scripts	PHP throughput
WordPress	Page throughput
Laravel	Response latency
Concurrent connections	Stability
Memory	RSS consumption
CPU	CPU utilization
Cached responses	Cache-hit performance
Uncached responses	Backend processing performance

Use identical hardware, PHP versions, applications and test conditions.

Performance targets must be established from baseline measurements, not assumed in advance.

9. Release Strategy
GoLiteSpeed 0.1 — MVP
HTTP/HTTPS
Static file serving
PHP-FPM
FastCGI
Virtual hosts
Basic rewrite engine
Logging
GoLiteSpeed 0.5 — Beta
Advanced PHP management
Page caching
Compression
Rate limiting
REST API
WordPress compatibility
GoLiteSpeed 1.0 — Production
Stable hosting functionality
Administration dashboard
SSL automation
Multiple PHP versions
Monitoring
Security hardening
Production documentation
Installation and upgrade system
10. CLI Design

The command-line interface will be named gslctl.

Example commands:

bash
gslctl install
gslctl start
gslctl stop
gslctl restart
gslctl reload
gslctl status

gslctl domain add example.com
gslctl domain remove example.com
gslctl domain list

gslctl php list
gslctl php set example.com 8.3

gslctl cache status
gslctl cache purge example.com

gslctl ssl issue example.com
gslctl config test
gslctl logs

11. Installation Strategy

Initial target distributions:

Ubuntu
Debian

Deployment features:

Single Go executable.
systemd service.
Automated installation.
PHP-FPM integration.
Configuration validation.
Log rotation.
Automatic service startup.
Package-based upgrades.
Backup and rollback.
12. First Development Sprint

The first sprint must produce a working server.

Tasks:

Initialize Go module.
Create project directories.
Implement configuration loader.
Implement HTTP listener.
Implement HTTPS listener.
Implement static file server.
Implement virtual host routing.
Implement FastCGI client.
Connect PHP-FPM through Unix sockets.
Execute PHP scripts.
Add access logging.
Add error logging.
Write integration tests.
Test with a real PHP-FPM installation.

Sprint 1 success criteria: GoLiteSpeed can serve static files and execute PHP scripts through PHP-FPM reliably.

13. Engineering Principles

The following rules should guide development:

Keep the server core independent of the dashboard.
Avoid unnecessary external dependencies.
Use Go's standard library wherever practical.
Use bounded resource pools.
Never allow unbounded request buffering.
Keep PHP-FPM processes independently managed.
Validate configuration before applying changes.
Make configuration reloads safe and atomic.
Test every major module independently.
Maintain backward-compatible configuration where practical.
Document supported Apache directives.
Benchmark before optimizing.
Never compromise tenant isolation for performance.
Maintain integration tests with real PHP applications.
14. Final Product Goals

GoLiteSpeed should eventually provide:

A high-performance Go web server.
Complete PHP-FPM integration.
Multi-domain hosting.
Multiple PHP versions.
Apache-style rewrite compatibility.
Full-page caching.
HTTP/2 and HTTP/3.
Reverse proxy and load balancing.
Security and tenant isolation.
Modern web administration.
REST API.
Easy Linux installation.
Production-grade monitoring.
Final Milestone

The first major objective is to create a stable Go-based web server that can run WordPress and Laravel applications through PHP-FPM.

After that, we will expand it into a complete hosting-grade platform.

Project principle: Build a reliable server first, a hosting engine second, and an administration platform third.
