# harbor-labeler

Single-shot Go binary deployed as a Kubernetes CronJob that attaches a global Harbor label (`running-<CLUSTER_NAME>` or `LABEL_NAME`) to running image digests and detaches it once pods stop.

## rules

- keep `cmd/harbor-labeler/main.go` limited to wiring; all logic belongs in `internal/labeler/`
- do not add Go dependencies without asking (direct deps are `k8s.io/{api,apimachinery,client-go}`; Harbor client is raw `net/http`)
- use stdlib `log` and stdlib `testing` (deliberate for a single-shot job)
- wrap errors as lowercase `fmt.Errorf("<gerund context>: %w", err)` without trailing punctuation
- design rationale is append-only in `docs/DECISIONS.md`
- atomic commits with area prefixes (`labeler:`, `chart:`, `ci:`, `nix:`, `e2e:`, `docs:`, `flake:`)

## architecture

Source routing:

- CLI entrypoint: `cmd/harbor-labeler/main.go`
- core logic & unit tests: `internal/labeler/` (`config.go`, `kubernetes.go`, `harbor.go`, `reconcile.go`)
- Helm chart: `chart/` (CronJob, RBAC, ServiceAccount, NetworkPolicy, optional custom-CA ConfigMap, optional PrometheusRule)
- Nix packaging & checks: `nix/` (package, `streamLayeredImage`, devshell, treefmt, nixbot effects)
- real-infrastructure e2e suite: `e2e/` (`run.sh`, `e2e_test.go`, `//go:build e2e`)
- CI & release workflows: `.github/workflows/{e2e.yml,e2e-skip.yml,publish.yml}`

Unit tests isolate the pipeline through two consumer-defined interfaces in `reconcile.go`: `HarborAPI` (`*Client`) and `ImageDiscovery` (`*KubeDiscovery`).

## verification

```bash
nix develop -c go test ./...
nix fmt
nix flake check
nix build .#image
nix develop -c ./e2e/run.sh   # kind + Harbor + chart (Linux + docker)
```

- `nix flake check` runs formatting, unit tests (`buildGoModule` check phase), OCI image build, `helm lint --strict`, `envFrom`, and all three `customCAs` chart variants
- `./result | docker load` loads the `streamLayeredImage` archive from `nix build .#image`

## releases

- `nix/package.nix` `version` is the source of truth (`chart/Chart.yaml` stays `0.1.0` and is overridden at package time)
- after `e2e` passes on `main`, `.github/workflows/publish.yml` publishes the OCI image, Helm chart, and GitHub Release when the version is new in GHCR

## sharp edges

- match images by digest, never tag: attribute each kubelet-attested `imageID` digest to both the `imageID` repo and `spec.image` repo (containerd digest dedup), filtered by `HARBOR_URL` host and port
- zero-images safety guard: abort before touching Harbor when discovery returns zero running images
- aggregate per-artifact errors via `errors.Join`, finish the run, and exit non-zero; skip `404` only on known proxy-cache projects (`registry_id != 0`)
- Harbor API quirks: `AddLabel` treats `409` as success, `RemoveLabel` treats `404` as success, `EnsureGlobalLabel` re-queries on `409` create races
- `Client.do` retries 3 times on transport/5xx errors only (never 4xx); nested repos double-encode (`sub/app` -> `sub%252Fapp`); listings paginate at `defaultPageSize = 100`
- keep `.github/workflows/e2e.yml` and `.github/workflows/e2e-skip.yml` `paths` / `paths-ignore` filters mirrored
