# Repository Guidelines

## Project Overview

harbor-labeler is a single-shot Go binary, deployed as a Kubernetes CronJob,
that marks container images in a Harbor registry with a global label (default
`running-<CLUSTER_NAME>`, or custom `LABEL_NAME`) while they run in the
cluster and detaches the label once they don't. Multi-cluster safe — each
cluster only touches its own label.

## Architecture & Data Flow

Two packages, linear pipeline, no daemon state, no goroutines:

```
cmd/harbor-labeler/main.go        wiring only
  LoadConfig()                    env -> Config (RegistryHost = HARBOR_URL host)
  NewKubeClient()                 in-cluster SA, kubeconfig fallback
  NewClient()                     Harbor v2 HTTP client
  NewKubeDiscovery()              clientset + registry host + pod phases
  Run()                           orchestration (reconcile.go):
    ImageDiscovery.RunningImages()  list all pods -> digest refs, host-filtered
    Reconcile()                     ensure/find label, plan diff, apply or dry-run
```

- `internal/labeler` holds all logic; `main.go` never contains any.
- Two consumer-defined interfaces in `reconcile.go` are the unit-test seams:
  `HarborAPI` (`*Client`) and `ImageDiscovery` (`*KubeDiscovery`).
- Load-bearing invariants:
  - **Match by digest, never tag**: digest comes from kubelet-attested
    `status.containerStatuses[].imageID` (+ init containers). Each digest is
    attributed to both the imageID repo and the matching container's
    `spec.image` repo (compensating containerd digest dedup), filtered by
    `HARBOR_URL`'s host (including port).
  - **Zero-images safety guard**: empty running set aborts before touching
    Harbor.
  - **Per-artifact failure tolerance**: warnings are logged and aggregated via
    `errors.Join`; the run continues and exits non-zero. 404s on known
    proxy-cache projects (`registry_id != 0`) are skipped; 404s on normal
    projects or when project listing failed remain errors.
  - **API idempotency & retries**: `AddLabel` treats 409 as success,
    `RemoveLabel` treats 404 as success, `EnsureGlobalLabel` re-looks-up on
    409 create races. `Client.do` retries 3× on transport errors/5xx only
    (never 4xx); nested repos are double-encoded (`sub/app` -> `sub%252Fapp`);
    listings paginate with `defaultPageSize = 100`.

## Key Directories

- `cmd/harbor-labeler/` — entry point (wiring only)
- `internal/labeler/` — config, k8s discovery, Harbor client, reconcile +
  co-located unit tests
- `e2e/` — real-infrastructure suite (`run.sh` + `e2e_test.go`)
- `chart/` — Helm chart (CronJob, RBAC, ServiceAccount, NetworkPolicy,
  optional custom-CA ConfigMap, optional PrometheusRule)
- `nix/` — package, OCI image, devshell, treefmt, nixbot effects
- `.github/workflows/` — `e2e.yml` + `e2e-skip.yml` (mirrored `paths` /
  `paths-ignore` filters must stay in sync) and `publish.yml` (runs after
  `e2e` on `main`; releases when `nix/package.nix` version is new in GHCR)
- `docs/` — `DECISIONS.md` (append-only design decision record)

## Development Commands

```bash
nix develop                 # go, gopls, kind, kubectl, helm (direnv: use flake)
go test ./...               # unit tests, no cluster/Harbor needed
go build ./cmd/harbor-labeler
nix fmt                     # treefmt: gofmt, nixfmt, deadnix, statix, yamlfmt, mdformat
nix flake check             # formatting, unit tests, binary, image, helm lint/templates
nix build                   # static binary
nix build .#image           # streamLayeredImage; ./result | docker load
helm template test ./chart  # render chart
nix develop -c ./e2e/run.sh # full e2e; docker required, Linux only
```

## Code Conventions

- Error wrapping: `fmt.Errorf("<gerund context>: %w", err)` — lowercase, no
  trailing punctuation.
- Plain stdlib `log` (deliberate for a single-shot job).
- No new dependencies without asking — direct deps are only
  `k8s.io/{api,apimachinery,client-go}`; Harbor client is raw `net/http`.
- Config is env-only (`LoadConfig`): `HARBOR_URL`, `HARBOR_USERNAME`,
  `HARBOR_PASSWORD`, plus `CLUSTER_NAME` (defaults label to
  `running-<CLUSTER_NAME>`) or `LABEL_NAME` (custom global label);
  `POD_PHASES` and `DRY_RUN` optional.
- `nix/package.nix` `version = "..."` is the single source of truth for
  releases; `Chart.yaml` stays `0.1.0` and is overridden at package time.
- Atomic commits with area prefixes (`labeler:`, `chart:`, `ci:`, `nix:`,
  `e2e:`, `docs:`, `flake:`).

## Testing & QA

- Stdlib `testing` only, table-driven where natural, one fake per seam:
  - `config_test.go` — env validation via `t.Setenv`
  - `kubernetes_test.go` — pure ref parsing + `fake.NewSimpleClientset`
  - `harbor_test.go` — `httptest.Server` (`retryDelay = 0`, `pageSize = 2`
    for pagination)
  - `reconcile_test.go` — in-memory `fakeHarbor` and `fakeDiscovery`
- `nix flake check` validates formatting, unit tests (in `buildGoModule`
  check phase), OCI image build, `helm lint --strict`, `envFrom`, and all
  three `customCAs` chart variants.
- E2E (`nix develop -c ./e2e/run.sh`) runs kind + Harbor + real binary +
  in-cluster chart (`//go:build e2e`; skips when env vars are unset).
