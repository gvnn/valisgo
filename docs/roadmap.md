# Roadmap

This document tracks the path from Valisgo's current state to a full open-source replacement for JFrog Artifactory + Xray and Sonatype Nexus + IQ Server.

## Where Things Stand

Working today:

- Four package formats: Generic (`file`), PyPI, npm, and Go modules.
- `local`, `proxy`, and `virtual` repositories with metadata caching and streaming proxy downloads.
- OIDC authentication (browser login + CLI login/logout + local auth-injecting proxy).
- Basic management API for listing/creating registries and repositories, plus a generated CLI client.
- Simple read-only web UI (`/browse`).
- PostgreSQL + Atlas migrations, local filesystem blob storage, and CI running unit + end-to-end protocol tests.

---

## Phase 1: Harden the Core

Fix existing bugs and finish the basics for the four current protocols before expanding scope.

### Bug Fixes & Security Hardening
- [x] Handle `nil` registry/repository in `databaseValidationMiddleware` (currently panics when a name does not exist).
- [x] Resolve upstream file URLs server-side from cached upstream metadata in PyPI and npm proxy downloads instead of trusting client `upstream` query params (prevents SSRF).
- [x] Validate `return_to` in `/login` so only local relative paths are allowed (prevents open redirects).
- [x] Check `w.Close()` errors in `BlobStorage.Put`.
- [x] Return proper HTTP error codes on PyPI/npm proxy download failures instead of empty `200 OK`.
- [x] Default `valisgo-cli proxy` and OAuth callback server to `127.0.0.1` instead of `0.0.0.0`.
- [ ] Fix virtual repository member ordering (`priority asc` vs `desc` mismatch with seed data), prevent dependency confusion (private/local package names shadow downstream proxies), and clean up `FallbackResponseWriter` header handling.
- [ ] Block uploads to `proxy` repositories consistently across all formats (currently only Go does this) and fix npm upload error handling/rollback.
- [ ] Wire the `-log-level` server flag properly, add HTTP client timeouts in `internal/proxy`, and bundle `docs/openapi.yaml` in the Docker image.

### Auth & RBAC
- [ ] Store verified OIDC claims (`sub`, `groups`, `email`) in request context instead of discarding the token.
- [ ] Replace the `"anon"` allow-all Casbin placeholder with default-deny per-registry and per-repository RBAC rules plus explicit admin bootstrap config.
- [ ] Validate OIDC token audience against an allowlist of client IDs rather than `SkipClientIDCheck: true`.
- [ ] Wire token auth (keyring / `--token`) into CLI management commands (`valisgo-cli registry ...`).
- [ ] Implement Workload Identity Federation (`--wif-file`, `--wif-env`) for passwordless CI usage.

### v0.1.0 Release & First-Run Experience
- [ ] Rename Go module from `valisgo` to `github.com/gvnn/valisgo` so `go install` works cleanly.
- [ ] Make `docker compose up` work out of the box (run migrations, seed sample data, and avoid `/etc/hosts` hacks for Dex).
- [ ] Rewrite `README.md` around the zero-dotfiles-token SSO proxy pitch, quick start, and honest alpha status; keep the full protocol roadmap here.
- [ ] Add `SECURITY.md`, `CONTRIBUTING.md`, and release automation to tag `v0.1.0` with binaries and a container image.

### Storage & Management API
- [ ] Migrate to content-addressed blob storage (`sha256` keys + `Blob` table) with multi-hash tracking (`sha256`, `sha1`, `sha512`, `md5`).
- [ ] Register S3, GCS, and Azure drivers from `gocloud.dev/blob`.
- [ ] Complete CRUD endpoints and validation for registries, repositories, and virtual repo members.
- [ ] Add `valisgo-cli repository` subcommands (list, create, delete, attach/detach virtual members).
- [ ] Show virtual repository packages in `/browse`.

---

## Phase 2: Scanning, SBOMs & Proxy Firewall

This is the core replacement for Xray and IQ Server, built directly into Valisgo for free.

### Advisory & Threat Feeds
- [ ] Build a scheduled feed syncer that compiles OSV (per-ecosystem zips + `modified_id.csv`), OpenSSF Malicious Packages, CISA KEV, and EPSS into a read-only SQLite bundle (`advisories.db`) stored in blob storage.
- [ ] Add atomic local reload of `advisories.db` on server and worker nodes.
- [ ] Support offline `advisories.db` build/import for air-gapped environments.
- [ ] Persist matched findings in Postgres (`findings` table) and re-evaluate only changed `(ecosystem, package_name)` components when a new bundle lands.

### SBOM & Component Indexing
- [ ] Set up River OSS (`riverqueue/river`) on Postgres with `--mode=all|api|worker` support and separate queues (`scans`, `feeds`, `webhooks`, `maintenance`).
- [ ] Generate CycloneDX and SPDX SBOMs on upload and proxy cache using Go-native libraries (`osv-scalibr` / `syft` + `cyclonedx-go`).
- [ ] Extract and index PURLs and SPDX licenses per blob in Postgres.
- [ ] Allow CI pipelines to upload application SBOMs linked to builds.

### Policy Engine & Proxy Firewall
- [ ] Policy rules scoped globally, per registry, or per repository:
  - Block known malicious packages.
  - Block by CVE severity, CVSS, KEV presence, or EPSS score.
  - Block or flag disallowed SPDX licenses.
  - Release-age cooldown (block or hide packages published less than N hours ago).
- [ ] Synchronous enforcement in proxy and virtual metadata/download paths.
- [ ] Quarantine state for blocked artifacts and time-boxed waivers (VEX) with audit logs.
- [ ] Automatic re-evaluation when advisory feeds update, plus webhook notifications.
- [ ] Impact search ("find every repo/package using CVE-X, PURL-Y, or license-Z") across API, CLI, and UI, with SARIF output for CI.

---

## Phase 3: More Protocols & Supply-Chain Artifacts

Add the remaining major formats in order of demand:

- [ ] **OCI / Docker Registry v2** — container images, OCI Helm charts, and the OCI 1.1 Referrers API (for storing SBOMs, Cosign signatures, and SLSA provenance alongside images).
- [ ] **Maven / Gradle** — POM/metadata generation, snapshot vs. release handling, proxy & virtual repos.
- [ ] **NuGet** — v3 service index, symbol packages.
- [ ] **Cargo** — sparse index protocol.
- [ ] **Linux OS repositories** — APT (Debian/Ubuntu), YUM/RPM, Alpine APK (pairs directly with OSV OS advisories).
- [ ] **Additional formats** — RubyGems, Composer, Conan, CocoaPods, Swift.

---

## Phase 4: Lifecycle, Governance & Scale

Features needed to run Valisgo as a company-wide artifact hub:

- [ ] **Build Info & Promotion** — record which artifacts a CI build produced and consumed; promote artifacts across repos (`dev` -> `staging` -> `release`) gated by passing security and license policies.
- [ ] **Retention & Garbage Collection** — policies to prune old versions/snapshots and expire unused proxy cache entries, plus unreferenced blob GC.
- [ ] **Web UI Upgrade** — searchable artifact browser, SBOM & dependency tree viewer, vulnerability/license dashboards, policy editor, and quarantine approval queue.
- [ ] **Observability & Operations** — Prometheus metrics, OpenTelemetry tracing, stateless horizontal scaling (separate API and worker modes), and repository replication/federation.
