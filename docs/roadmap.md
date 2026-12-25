# Roadmap

This document tracks the path from Valisgo's current state to a full open-source replacement for JFrog Artifactory + Xray and Sonatype Nexus + IQ Server.

## Where Things Stand

Working today:

- Four package formats: Generic (`file`), PyPI, npm, and Go modules.
- `local`, `proxy`, and `virtual` repositories with metadata caching and streaming proxy downloads (Generic has no `proxy` mode yet).
- OIDC authentication (browser login + CLI login/logout + local auth-injecting proxy).
- Basic management API for listing/creating registries and repositories, plus a generated CLI client (which only works through `valisgo-cli proxy` until it can send a token itself).
- Simple read-only web UI (`/browse`).
- PostgreSQL + Atlas migrations, local filesystem blob storage, and CI running unit + end-to-end protocol tests.

Known to be missing today: any authorization beyond "has a valid token". See Phase 1.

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

### 1. Fix First: Broken Behavior in Shipped Protocols
Small, independent fixes that do not need to wait for the storage redesign. Each needs a regression test.

- [x] Stop overwriting published files (simultaneous uploads can still race until content-addressed storage lands). No race is needed today: republishing an existing npm version replaces the blob and returns `201`; Go replaces the blob and then returns `500`; and a PyPI upload for package `evil` can replace a file belonging to package `victim` by reusing its filename. Return `409` before touching storage, and never delete a pre-existing blob on rollback (PyPI, Generic).
- [x] Fix scoped npm packages. Clients request metadata as `/@scope%2fname`, which returns `400`, so scoped installs fail through every repository type. Scoped publishes also return `201` but store the version as `unknown`, and the tarball then returns `404`. Add a scoped package to the npm integration test.
- [x] Map upstream metadata errors correctly: a missing package upstream currently returns `500` (npm, Go) or `502` (PyPI) instead of `404`, which breaks client fallback such as `GOPROXY=valisgo,direct`. In virtual repos the opposite happens: a failing proxy member is skipped, so an upstream outage looks like a missing package (`404`) or silently leaves out versions. Also stop returning raw error text, which can include database messages, in Go metadata `500` responses.
- [x] Implement Go `/@latest` (currently `400`), needed for modules without tagged versions, in all three repository types.
- [x] Return errors for npm uploads that fail or do nothing. Storage and database failures are logged but still answer `201`, as do `npm deprecate`-style requests without attachments.
- [x] Validate uploads against their target: npm payload name must match the URL, and PyPI filenames must match the declared name and version.
- [x] Block uploads to `proxy` repositories in PyPI, npm, and Generic (only Go does this today).
- [x] Persist rotated refresh tokens in `valisgo-cli proxy`. The keyring is only written at login, so providers that rotate refresh tokens can force a new login after the proxy restarts.

### Test Reliability & Ergonomics
Keep tests trustworthy, runnable without Postgres where possible, and easy to write for upcoming Phase 1 work (focus on catching real bugs and clear failures, not reducing line counts).

- [ ] Harden integration tests so failures cannot slip past CI: remove `,direct` from `GOPROXY` in the Go test, fail on `curl` upload errors (`-f`) with a fresh version per run and an isolated `GOMODCACHE`, add an `/@latest` case for a public untagged module (e.g. `golang.org/x/exp`, whose upstream `/@v/list` is empty) through the virtual repository, and check client errors and assert `201` with unique names in `tests/integration/management_test.go`.
- [ ] Make management API tests easy to write and run without Postgres: add in-memory registry and repository stores with error injection and response helpers so handler tests can cover status codes, lists, and `500` store failures without a live database.
- [ ] Reuse shared in-memory stores in `internal/artifact` tests so they enforce the same unique-index rules and error injection as protocol tests.
- [x] Test auth failures Dex can't easily produce (expired, badly signed, wrong issuer, failed token exchange) using `go-oidc`'s `oidctest`, replacing the handwritten OIDC servers. Keep Dex for the end-to-end flow, and check there that requests without a token are rejected.
- [x] Test that the login callback rejects a missing or mismatched `state` (its CSRF protection) and a missing `code`. Only successful logins are covered today.
- [ ] Test that `valisgo-cli proxy` adds the right token to forwarded requests, and answers `401` without contacting the server when it cannot get one. Its handler is built inside `Start`, so extract it first.
- [ ] Add a CI check that fails when the migrations no longer match the Go models, i.e. when Atlas would generate a new one.
- [ ] Check setup and query errors in `internal/store` Postgres tests so failures report clear messages instead of panicking on nil results, and add tests for the package and package-file stores, including their unique indexes.

### 2. Artifact Integrity & Storage
- [ ] Migrate to content-addressed blob storage (`sha256` keys + `Blob` table) with multi-hash tracking (`sha256`, `sha1`, `sha512`, `md5`), writing to a temporary blob and committing in a DB transaction so concurrent uploads cannot overwrite or delete published artifacts either. Include a migration for existing `{repoID}/{path}` blobs and basic GC of unreferenced and abandoned temporary blobs, since repository deletion depends on it.
- [ ] Scope file lookups by `(package_id, filename)` instead of `(repository_id, filename)` so scoped npm packages (e.g. `@evil/core` vs `@babel/core`) and cross-package uploads cannot collide. PyPI download URLs (`/packages/{filename}`) carry no package name today, so they must change too.
- [ ] Verify upstream checksums on proxy downloads before caching or serving (PyPI SHA-256, npm SRI/`shasum`), proven with `TestTamperedDownloadIsNeverCachedOrServed`. This means spooling to a temporary blob and serving after verification, replacing the current `TeeReader` streaming described in `architecture.md`.
- [ ] Decouple shared upstream fetches from the first caller: a client disconnect currently cancels the fetch for every request waiting on it. Also handle upstream responses without a length, which are recorded with size `-1`.
- [ ] Preserve upstream/local safety metadata: PyPI `yanked`, `requires-python`, and provenance; local npm `dependencies`, `dist-tags` (don't clobber `latest` on `--tag beta`; it is currently whichever row the database returns last).
- [ ] Support `HEAD` (currently `405`), `Range`, `ETag`, and `Content-Length` on artifact downloads.
- [ ] Register S3, GCS, and Azure drivers from `gocloud.dev/blob`.

### 3. Proxy, Virtual Repo & Server Hardening
- [x] Fix `FallbackResponseWriter` header isolation on 404 fallback and remove unused `internal/server/registries/fallback.go`.
- [x] Prevent dependency confusion in virtual repos so local/private packages shadow downstream proxies and fail closed on local member errors (PyPI, npm, Go), proven with `TestPublicPackageCannotOverridePrivatePackage`.
- [ ] Add reserved package names and prefixes (e.g. `@acme/*`, `acme-*`, `go.acme.com/*`) that virtual repos never look up through a proxy. Today only names already published locally are protected, so unpublished private names, including new Go major versions such as `go.acme.com/lib/v2`, are still sent upstream.
- [ ] Allow marking a `proxy` repository as private, so packages from another private registry also take precedence over public proxies in a virtual repo. Only packages in non-proxy members count as private today.
- [ ] Document safe client setup for virtual repos: `GOPROXY=valisgo,direct` lets Go fetch versions missing from Valisgo straight from the public source, so use `GOPROXY=valisgo` for full protection. Also explain that publishing a local copy of a public package hides all its public versions.
- [ ] Harden `valisgo-cli proxy` against CSRF/DNS rebinding: allow only loopback `Host` values and reject foreign `Origin` headers.
- [ ] Return `404` on Go `/sumdb/.../supported` probes so `GOSUMDB` verification works through Valisgo without forcing `GOSUMDB=off`.
- [ ] Block private and link-local/metadata IPs on upstream proxy connections and redirects (SSRF defense), with an explicit allowlist for internal upstreams.
- [ ] Add HTTP server timeouts, `internal/proxy` client timeouts, upload/metadata size limits, and cache revalidation TTL/deduplication (avoid revalidating on every hit). Define what happens when upstream removes a package: today its cached metadata is served forever, which matters when the removal was for malware.
- [ ] Add graceful shutdown, `/healthz` and `/readyz` endpoints, and a configurable listen address (`:8080` is hardcoded).
- [ ] Add a configured public URL and only trust `X-Forwarded-*` headers from known proxies; npm tarball URLs are built from them today.
- [ ] Wire the `-log-level` server flag properly and refuse unsafe defaults (`web-secret-key`, `sslmode=disable`) outside an explicit `--dev` mode.
- [ ] Run the Docker container as a non-root user and bundle `docs/openapi.yaml` in the image.
- [ ] Upgrade Go and dependencies with known advisories (`go-jose`, `x/net`, `x/text`, `x/crypto`, `grpc`, `otel`, `chi`; use `govulncheck` to see which are reachable), and pin CI actions, Docker images, and scripts (remove unpinned `wait-for` download).

### 4. Auth, RBAC & Audit
- [ ] Store verified OIDC claims (`sub`, `groups`, `email`) in request context instead of discarding the token.
- [ ] Validate OIDC token audience against an allowlist of client IDs rather than `SkipClientIDCheck: true`, with explicit negative tests (`TestTokenForAnotherAppIsRejected`, missing and expired tokens).
- [ ] Add PKCE and `nonce` validation to the OIDC login flows.
- [ ] Replace the `"anon"` allow-all Casbin placeholder with default-deny RBAC enforced on the resolved repository (covering `/registries`, `/browse`, and virtual repos), add a DB migration to delete the persisted `"anon"` rule, and add explicit admin bootstrap config, proven with `TestReadOnlyUserCannotPublish`. Decide how virtual repo access applies to members: npm and PyPI metadata link downloads to the member repository, not the virtual one.
- [ ] Wire token auth (keyring / `--token`) into CLI management commands (`valisgo-cli registry ...`) and implement Workload Identity Federation (`--wif-file`, `--wif-env`) for CI. Both flags are already exposed but do nothing.
- [ ] Support multiple trusted OIDC issuers on the server, each with its own allowed audiences and claim rules, so CI tokens (GitHub Actions, GitLab) are accepted alongside the company login. Only one issuer is supported today, so the CLI side of Workload Identity Federation is not enough on its own.
- [ ] Accept tokens as HTTP Basic passwords (with a `WWW-Authenticate` challenge) so `pip`, `npm`, and later Maven and Docker can authenticate in CI without the local proxy.
- [ ] Add an append-only audit log recording who published, deleted, or modified repositories/artifacts.
- [ ] Add a download log recording user or CI identity, package, version, repository, time, and client IP, with configurable retention. Depends on keeping verified OIDC claims. Start collecting early: download history cannot be reconstructed after an incident.

### 5. Management API & v0.1.0 Release
- [ ] Complete CRUD endpoints for registries, repositories, and virtual repo members (members can only be created by the seed script today). Validate names, formats, types, and upstream URLs; reject unsupported combinations such as Generic `proxy` or nested virtual repos; and stop decoding requests straight into the database model, which lets clients set `ID`.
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
- [ ] Add projects: a name, an owner to contact during an incident, and trust rules mapping CI identities to the project by `(issuer, stable ID)` (GitHub `repository_id`, GitLab `project_id`) rather than by name, which can change or be reused, plus the default branch and release tag pattern. IDs are only unique within one issuer. Reject unknown CI identities by default, with optional auto-registration for allowed organizations. For CI without OIDC, support revocable tokens limited to one project.
- [ ] Allow CI pipelines to upload application SBOMs. Take the project and build (commit, run ID, branch) from the verified CI identity, never from the SBOM or request; the pipeline supplies only a component name (for monorepos) and the `sha256` digest of the output, which links the SBOM to build info and deployment records. With project-scoped tokens, record build details as self-reported.

### Policy Engine & Proxy Firewall
- [ ] Policy rules scoped globally, per registry, or per repository:
  - Release-age cooldown (block or hide packages published less than N hours ago). Ship this first: it needs only upstream timestamps, not feeds, SBOMs, or workers.
  - Manual emergency blocklist by package, version/range, or PURL so admins can block a zero-day immediately before an advisory exists. Applies to local repositories and already-cached files too, and records who blocked what and why. Ship alongside the cooldown: it needs no feeds, SBOMs, or workers either.
  - Block known malicious packages.
  - Block by CVE severity, CVSS, KEV presence, or EPSS score.
  - Block or flag disallowed SPDX licenses.
- [ ] Synchronous enforcement in local, proxy, and virtual metadata/download paths.
- [ ] Quarantine state for blocked artifacts and time-boxed waivers (VEX) with audit logs.
- [ ] Automatic re-evaluation when advisory feeds update, plus webhook notifications.
- [ ] Impact search ("find every repo/package using CVE-X, PURL-Y, or license-Z") across API, CLI, and UI, with SARIF output for CI.
- [ ] "Who is exposed" report for a package version, version range, or CVE, combining the download log, application SBOMs, and (once available) build info. It must work by package and version alone, since a zero-day may not have a CVE or advisory yet. Group results into deployed (any age or branch), current (latest default-branch build and supported releases), and other builds. Collapse other builds by default, except for malicious packages, where any build that installed one is an incident. Present download counts as an estimate: one download can reach many machines, and local caches or direct downloads bypass Valisgo.

---

## Phase 3: More Protocols & Supply-Chain Artifacts

Add the remaining major formats in order of demand:

- [ ] **OCI / Docker Registry v2** — container images, OCI Helm charts, and the OCI 1.1 Referrers API (for storing SBOMs, Cosign signatures, and SLSA provenance alongside images).
- [ ] **Maven / Gradle** — POM/metadata generation, snapshot vs. release handling, proxy & virtual repos.
- [ ] **Terraform / OpenTofu modules** — module registry protocol with service discovery (`/.well-known/terraform.json`), a rule mapping module namespaces to repositories, and authenticated archive downloads. `local` first, then proxy & virtual repos.
- [ ] **Terraform / OpenTofu providers** — caching network mirror for public providers (`proxy`), with short-lived signed URLs because Terraform sends no credentials when downloading archives from a mirror. Then private provider publishing (`local`) through the provider registry protocol, with GPG-signed checksums, and virtual repos.
- [ ] Terraform client access, needed by both formats: serve over HTTPS, which Terraform requires, and add a `valisgo-cli` credentials helper, since the plain-HTTP `valisgo-cli proxy` can't be used.
- [ ] **NuGet** — v3 service index, symbol packages.
- [ ] **Cargo** — sparse index protocol.
- [ ] **Linux OS repositories** — APT (Debian/Ubuntu), YUM/RPM, Alpine APK (pairs directly with OSV OS advisories).
- [ ] **Hex** — Erlang, Elixir, and Gleam packages for both Mix and `rebar3`. Pass upstream signatures through in `proxy` repos; sign registry data with a Valisgo key in `local` and virtual repos.
- [ ] **Hugging Face** — caching proxy for models and datasets.
- [ ] **Editor extensions** — caching proxy and private publishing for VS Code-compatible extensions, starting with Open VSX.
- [ ] **Additional formats** — classic Helm repositories, RubyGems, Composer, Conan, CocoaPods, Swift, Conda, Pub (Dart/Flutter), CRAN, Ansible Galaxy.

---

## Phase 4: Lifecycle, Governance & Scale

Features needed to run Valisgo as a company-wide artifact hub:

- [ ] **Build Info & Promotion** — record which artifacts a CI build produced and consumed; promote artifacts across repos (`dev` -> `staging` -> `release`) gated by passing security and license policies.
- [ ] **Deployment Records** — let CI/CD pipelines and Kubernetes report which artifacts are deployed where, so the exposure report can count affected systems rather than only downloads and builds.
- [ ] **Retention & Garbage Collection** — policies to prune old versions/snapshots and expire unused proxy cache entries (basic blob GC lands in Phase 1).
- [ ] **Web UI Upgrade** — searchable artifact browser, SBOM & dependency tree viewer, vulnerability/license dashboards, policy editor, and quarantine approval queue.
- [ ] **Observability & Operations** — Prometheus metrics, OpenTelemetry tracing, stateless horizontal scaling (separate API and worker modes, Casbin policy reload across replicas), and repository replication/federation.
