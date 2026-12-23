# Architecture

Valisgo is a package registry and artifact security platform written in Go. The goal is to cover what teams typically buy JFrog Artifactory + Xray or Sonatype Nexus + IQ Server for—hosting, proxying, scanning, SBOMs, and dependency firewalling—in one free, self-hostable system.

## Design Constraints

A few constraints guide most of the technical choices here:

- **Small operational footprint.** One Go binary (optionally split into API and worker processes at scale), PostgreSQL, and object storage. No JVM tuning, no Elasticsearch cluster, and no Kafka just to get started.
- **Security is part of the registry, not an add-on.** Scanning, SBOM generation, and proxy blocking share the same database and storage layer as the package handlers.
- **Open data feeds, air-gap friendly.** Public threat feeds (OSV, OpenSSF Malicious Packages, CISA KEV, EPSS) are compiled into a single read-only SQLite file (`advisories.db`). Once copied over, the server can run completely offline.
- **Bring your own identity.** Valisgo does not store user accounts or passwords. Authentication is delegated to an OIDC provider, with Casbin handling permissions.

## System Overview

```
                     +-------------------------+
  go / npm / pip --> | valisgo-cli proxy       | (local auth injection)
                     +------------+------------+
                                  | HTTP + Bearer token
                                  v
                     +-------------------------+      +------------------+
  browser / CI   --> | valisgo server          | ---> | advisories.db    |
                     |  /manage      (REST)    |      | (local read-only |
                     |  /registries  (formats) |      |  SQLite bundle)  |
                     |  /browse      (HTML UI) |      +------------------+
                     |  /login, /callback      |               ^
                     +-----+-------------+-----+               | (pulled & swapped
                           |             |                     |  from blob storage)
              +------------+             +------------+        |
              v                                       v        |
     +-----------------+                     +-----------------+--+
     | PostgreSQL      | <------------------ | Worker             |
     | - metadata      |   River jobs        | - SBOM / PURLs     |
     | - components    |   (SKIP LOCKED)     | - license check    |
     | - findings      |                     | - build/sync       |
     | - policies      |                     |   advisories.db    |
     | - Casbin rules  |                     +---------+----------+
     +-----------------+                               |
                                                       v
                                              +-----------------+
                                              | Blob Storage    |
                                              | (file/S3/GCS/Az)|
                                              +-----------------+
```

## Core Components

### Server and Routing (`cmd/server`, `internal/server`)

The HTTP layer uses `chi` and is split into four route groups:

- `/manage` — JSON API for managing registries, repositories, policies, and scans. Spec lives in `docs/openapi.yaml` and drives the generated CLI client (`cmd/cli/client`).
- `/registries/{registry}/repositories/{repo}/*` — Protocol endpoints. Middleware resolves the registry and repository from Postgres, puts them in request context, and hands off to the matching protocol router.
- `/browse` — Server-rendered HTML UI for browsing registries, packages, files, and scan results.
- `/login` and `/callback` — Browser OIDC flow that exchanges the authorization code and stores the token in an `HttpOnly` cookie.

### Protocol Handlers (`internal/registry/*`)

Each package format implements `registry.Protocol` (`MountRoutes() chi.Router`). Currently implemented: `file`, `pypi`, `npm`, and `golang`.

Every protocol supports three repository modes:

- **Local** — Artifacts uploaded directly to Valisgo.
- **Proxy** — Read-through cache in front of an upstream registry (PyPI, npmjs, proxy.golang.org, etc.). Metadata uses stale-while-revalidate caching; artifact downloads stream straight to the client with `io.TeeReader` while writing to storage and computing hashes, deduplicated via `singleflight` (`internal/proxy`).
- **Virtual** — Combines multiple local and proxy repositories behind one URL, resolving metadata and downloads in priority order.

### Storage (`internal/storage`)

Storage sits behind a thin `Storage` interface backed by `gocloud.dev/blob`. Right now only `fileblob` is imported in `cmd/server/main.go`, and keys are prefixed by `{repoID}/{path}`.

The planned move is to **content-addressed storage** (`blobs/sha256/{aa}/{bb}/{digest}`):

- Identical files across proxy caches, virtual members, or promoted repos are stored once.
- Promoting an artifact between repos (e.g. `dev` to `prod`) is a metadata operation, not a file copy.
- Each unique blob only needs to be scanned once.
- Enabling S3, GCS, and Azure is just importing the corresponding `gocloud.dev/blob` drivers.

### Data Model (`internal/domain`, `internal/store`)

Database schemas are defined as GORM structs and managed with Atlas migrations (`migrations/postgres/`).

Current hierarchy:

```
Registry (name, format)
  └── Repository (name, type, upstream_url)
        ├── VirtualRepoMember (virtual_repo_id, member_repo_id, priority)
        └── Package (name, normalized_name)
              └── PackageFile (version, filename, hash, size, blob_key)
```

Planned additions for storage and security:

- **Blob** — `sha256` (PK), `sha1`, `sha512`, `md5`, `size`, `storage_key`, `scan_status`. Referenced by `PackageFile` (which also gains `purl`, `published_at`, and `quarantine_status`).
- **Component & SBOM** — Each scanned blob produces a CycloneDX/SPDX SBOM stored in blob storage, plus normalized component rows (`purl`, `name`, `version`, `license`) in Postgres.
- **Finding** — Matches between stored components and advisories (`blob_sha256`, `purl`, `advisory_id`, `cve_id`, `severity`, `fixed_version`, `in_kev`, `epss`). Only findings for artifacts actually hosted or proxied live in Postgres.
- **Policy & Waiver** — Rules scoped to a global default, registry, or repository, plus time-boxed exceptions (VEX) with an actor and reason.

Public advisory feeds themselves do **not** live in Postgres. Full OSV across language and OS ecosystems is millions of records, and upserting that volume into Postgres on a schedule creates unnecessary WAL and vacuum churn. Instead, a background job builds a compact, read-only SQLite file (`advisories.db`) indexed by `(ecosystem, package_name)` and `advisory_id`, uploads it to blob storage, and each server/worker node pulls it to local disk and swaps its `*sql.DB` handle atomically.

Indexing components by Package URL (`pkg:pypi/requests@2.31.0`, `pkg:npm/...`, `pkg:golang/...`) is what makes continuous re-scanning cheap. When a new `advisories.db` is built, the worker records which `(ecosystem, package_name)` pairs changed, queries Postgres for only the stored components matching those packages, and updates `findings` without re-reading blobs from object storage.

### Authentication and Authorization (`internal/auth`, `internal/server/casbin.go`)

- **OIDC**: The server validates Bearer tokens (CLI, proxy, CI) and `access_token` cookies (browser) against the configured OIDC issuer.
- **CLI Local Proxy (`cmd/cli/proxy`)**: Most package managers (`pip`, `npm`, `go`) cannot run an OIDC login flow. `valisgo-cli login` stores a refresh token in the OS keyring, and `valisgo-cli proxy` runs a local reverse proxy that refreshes and injects the Bearer token on each request.
- **RBAC**: Casbin with `gorm-adapter` stores policies in Postgres. Currently stubbed to allow `"anon"` everywhere; the next step is extracting the verified OIDC subject and groups from the token and enforcing per-registry and per-repository actions (`read`, `write`, `delete`, `promote`, `waive`, `admin`).

## Scanning, SBOMs, and the Proxy Firewall

Security runs on two paths so downloads stay fast while still catching bad dependencies before they reach developers or CI.

### 1. Synchronous Proxy Firewall (at request time)

When a client requests package metadata or downloads an artifact through a proxy or virtual repository, a firewall check runs before returning it:

- **Malware & CVE check**: Look up `(ecosystem, package_name)` in the local read-only `advisories.db` (sub-millisecond, no Postgres hit), evaluate the version range in Go using the ecosystem's real version comparator, and check against the repo's policy.
- **Release-age cooldown**: Optionally block or hide versions published more recently than a configured window (for example, 48 hours) using upstream timestamps (`upload-time` in PyPI, `time` in npm, `.info` `Time` in Go). This stops fast-moving supply chain attacks before advisories even exist.
- **Enforcement**: Blocked versions are either filtered out of metadata responses or rejected with `403 Forbidden` and placed in quarantine so an admin can review or waive them.

### 2. Asynchronous Deep Scan (background worker)

Whenever a new blob is uploaded or cached:

1. A `scan_blob` job is enqueued in the same Postgres transaction via River (deduplicated by `blob_sha256` so the same blob is never scanned twice).
2. The worker reads the blob from storage and runs Go-native extractors (such as `osv-scalibr` / `syft` + `cyclonedx-go`) to produce an SBOM and detect licenses and nested/vendored dependencies.
3. Extracted PURLs are written to Postgres, checked against the local `advisories.db`, and any matched findings are saved in Postgres.
4. When a new `advisories.db` bundle is published, the worker re-evaluates only the stored components whose `(ecosystem, package_name)` changed, updates findings, and fires webhooks if a policy is newly violated.

## Background Jobs

Async work runs on **River OSS** (`riverqueue/river`) backed by the same PostgreSQL database (`pgx/v5`), avoiding a separate broker like Redis or Kafka. River's tables live in their own Postgres schema alongside the Atlas-managed application tables.

The same `valisgo` binary runs in one of three modes (`--mode=all|api|worker`, defaulting to `all`): single-process deployments run HTTP and workers together, while larger deployments can split API servers from scan workers.

Jobs are split across dedicated queues so heavy batch work doesn't delay fresh uploads:

- **`scans`** — `scan_blob` (deduplicated by `blob_sha256`), `reevaluate_packages`.
- **`feeds`** — periodic `sync_advisories` job that builds and publishes `advisories.db`.
- **`webhooks`** — outbound policy/quarantine notifications with retry and backoff.
- **`maintenance`** — periodic `gc_blobs` and `enforce_retention` cleanup jobs.

Workers enforce per-job timeouts and retry caps so malformed or oversized archives fail cleanly (`scan_status = 'failed'`) instead of looping or taking down API requests.

## Non-Goals (for now)

- **Built-in user/password management.** Delegating to OIDC (Dex, Keycloak, Okta, GitHub, etc.) keeps auth code small and fits how teams already manage access.
- **Proprietary vulnerability research.** Relying on OSV, OpenSSF Malicious Packages, KEV, and EPSS keeps everything free and auditable.
- **Heavy external infrastructure.** A single binary with Postgres and a disk/S3 bucket should always remain a valid deployment.
