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

Fix existing integrity, security, and correctness gaps across the four current protocols before expanding scope.

### Completed
- [x] Handle `nil` registry/repository in `databaseValidationMiddleware` (currently panics when a name does not exist).
- [x] Resolve upstream file URLs server-side from cached upstream metadata in PyPI and npm proxy downloads instead of trusting client `upstream` query params (prevents SSRF).
- [x] Validate `return_to` in `/login` so only local relative paths are allowed (prevents open redirects).
- [x] Check `w.Close()` errors in `BlobStorage.Put`.
- [x] Return proper HTTP error codes on PyPI/npm proxy download failures instead of empty `200 OK`.
- [x] Default `valisgo-cli proxy` and OAuth callback server to `127.0.0.1` instead of `0.0.0.0`.
- [x] Fix virtual repository member ordering (`priority asc` vs `desc` mismatch with seed data).

### 1. Artifact Integrity & Storage
- [ ] Migrate to content-addressed blob storage (`sha256` keys + `Blob` table) with multi-hash tracking (`sha256`, `sha1`, `sha512`, `md5`), writing to a temporary blob and committing in a DB transaction so published artifacts can never be silently overwritten or deleted by concurrent uploads.
- [ ] Scope file lookups by `(package_id, filename)` instead of `(repository_id, filename)` so scoped npm packages (e.g. `@evil/core` vs `@babel/core`) and cross-package uploads cannot collide.
- [ ] Verify upstream checksums on proxy downloads before caching or serving (PyPI SHA-256, npm SRI/`shasum`), proven with `TestTamperedDownloadIsNeverCachedOrServed`.
- [ ] Preserve upstream/local safety metadata: PyPI `yanked`, `requires-python`, and provenance; local npm `dependencies`, `dist-tags` (don't clobber `latest` on `--tag beta`), and scoped npm package upload/download handling.
- [ ] Block uploads to `proxy` repositories consistently across all formats (currently only Go does this) and fix npm upload error handling.
- [ ] Register S3, GCS, and Azure drivers from `gocloud.dev/blob`.

### 2. Proxy, Virtual Repo & Server Hardening
- [ ] Fix `FallbackResponseWriter` header isolation on 404 fallback and remove unused `internal/server/registries/fallback.go`.
- [ ] Prevent dependency confusion in virtual repos so local/private packages shadow downstream proxies and fail closed on local member errors (PyPI, npm, Go), proven with `TestPublicPackageCannotOverridePrivatePackage`.
- [ ] Harden `valisgo-cli proxy` against CSRF/DNS rebinding: allow only loopback `Host` values and reject foreign `Origin` headers.
- [ ] Return `404` on Go `/sumdb/.../supported` probes so `GOSUMDB` verification works through Valisgo without forcing `GOSUMDB=off`.
- [ ] Block private and link-local/metadata IPs on upstream proxy connections and redirects (SSRF defense), with an explicit allowlist for internal upstreams.
- [ ] Add HTTP server timeouts, `internal/proxy` client timeouts, upload/metadata size limits, and cache revalidation TTL/deduplication (avoid revalidating on every hit).
- [ ] Wire the `-log-level` server flag properly and refuse unsafe defaults (`web-secret-key`, `sslmode=disable`) outside an explicit `--dev` mode.
- [ ] Run the Docker container as a non-root user and bundle `docs/openapi.yaml` in the image.
- [ ] Upgrade Go and vulnerable dependencies reported by `govulncheck` (`go-jose`, `x/net`, `x/text`, `grpc`, `otel`), and pin CI actions, Docker images, and scripts (remove unpinned `wait-for` download).

### 3. Auth, RBAC & Audit
- [ ] Store verified OIDC claims (`sub`, `groups`, `email`) in request context instead of discarding the token.
- [ ] Validate OIDC token audience against an allowlist of client IDs rather than `SkipClientIDCheck: true`, with explicit negative tests (`TestTokenForAnotherAppIsRejected`, missing and expired tokens).
- [ ] Add PKCE and `nonce` validation to the OIDC login flows.
- [ ] Replace the `"anon"` allow-all Casbin placeholder with default-deny RBAC enforced on the resolved repository (covering `/registries`, `/browse`, and virtual repos), add a DB migration to delete the persisted `"anon"` rule, and add explicit admin bootstrap config, proven with `TestReadOnlyUserCannotPublish`.
- [ ] Wire token auth (keyring / `--token`) into CLI management commands (`valisgo-cli registry ...`) and implement Workload Identity Federation (`--wif-file`, `--wif-env`) for CI.
- [ ] Add an append-only audit log recording who published, deleted, or modified repositories/artifacts.

### 4. Management API & v0.1.0 Release
- [ ] Complete CRUD endpoints and validation for registries, repositories, and virtual repo members.
- [ ] Add `valisgo-cli repository` subcommands (list, create, delete, attach/detach virtual members) and show virtual repository packages in `/browse`.
- [ ] Trigger CI on `pull_request` in addition to `push`, and add `govulncheck`, Dependabot, and OpenSSF Scorecard.
- [ ] Rename Go module from `valisgo` to `github.com/gvnn/valisgo` so `go install` works cleanly.
- [ ] Make `docker compose up` work out of the box (run migrations, seed sample data, and avoid `/etc/hosts` hacks for Dex).
- [ ] Add `SECURITY.md`, `CONTRIBUTING.md`, and a one-page `docs/threat-model.md` (what Valisgo protects against, what it doesn't, and token lifecycle).
- [ ] Rewrite `README.md` around the zero-dotfiles-token SSO proxy pitch, quick start, honest alpha status, and links to the security tests; keep the full protocol checklist here.
- [ ] Add release automation to tag `v0.1.0` with signed GitHub build provenance attestations, an SBOM, binaries, and a container image.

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
