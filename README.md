# harbor-labeler

A Kubernetes CronJob that labels container images in [Harbor](https://goharbor.io/)
with a global label (default `running-<cluster>`, or any custom `LABEL_NAME`)
while pods in your cluster use them, and removes the label once they don't.

Harbor knows what it stores, not what your clusters run. `harbor-labeler`
bridges that gap by digest, safely across multiple clusters.

## Why use it

- **Vulnerability reports for what actually runs** — Harbor's CVE export
  filters by label, turning a noisy registry-wide dump into a focused list of
  CVEs affecting live workloads.
- **Safer cleanup & retention reviews** — cross-check retention dry runs or
  write label-aware cleanup scripts that skip anything carrying `running-*`.
- **Replicate or preheat the working set** — Harbor replication rules and P2P
  preheat policies filter by label, so you can mirror only live production
  images to a DR or air-gapped registry.
- **Multi-cluster inventory** — each cluster manages only its own global
  `running-<cluster>` label, so Harbor shows at a glance where every digest is
  running.

> **Note:** Harbor labels are advisory. Harbor's built-in tag retention,
> immutable tag rules, and garbage collection cannot filter by label and will
> still delete labeled artifacts. See
> [Using the label in Harbor](#using-the-label-in-harbor).

## How it works

```
Kubernetes Pods (all namespaces)
  └─ status.containerStatuses[].imageID (+ initContainers, spec.image repos)
       └─ filtered by HARBOR_URL host (including port)
            └─ Harbor global label "running-<CLUSTER_NAME>"
                 ├─ attach to running digests
                 └─ detach from digests no longer running
```

- **Matched by digest, never tag** — digests come from kubelet-attested
  `imageID`. Each digest is attributed to both the kubelet's repository and the
  container's `spec.image` repository to handle containerd digest deduplication.
- **Multi-cluster safe** — each cluster only touches its own
  `running-<CLUSTER_NAME>` label.
- **Zero-images safety guard** — if pod discovery returns zero matching images,
  the run aborts before touching Harbor so a misconfiguration can never strip
  all labels.
- **Fault-tolerant** — individual artifact/project errors are logged and
  aggregated; the run finishes the rest and exits non-zero. Missing artifacts
  (404) are skipped only on Harbor proxy-cache projects (`registry_id != 0`).

## Quick Start

### 1. Create a Harbor system robot account

Grant the following permissions:

- **Global:** `label` (create, list), `project` (list)
- **Projects:** `repository` (list), `artifact` (list), `artifact-label`
  (create, delete)

### 2. Install with Helm

Store `HARBOR_PASSWORD` in a Kubernetes Secret and install the chart:

```yaml
# values.yaml
harborLabeler:
  schedule: "0 * * * *"
  env:
    HARBOR_URL: "https://harbor.example.com"
    HARBOR_USERNAME: "robot$labeler"
    CLUSTER_NAME: "production"
  envFrom:
    - secretRef:
        name: harbor-labeler-credentials # contains HARBOR_PASSWORD
```

```bash
helm install harbor-labeler oci://ghcr.io/fosskar/charts/harbor-labeler -f values.yaml
```

The chart creates a dedicated ServiceAccount, cluster-wide `pods/list` RBAC,
and a NetworkPolicy allowing DNS plus TCP ports `443` and `6443` (adjust
`networkPolicy.egressPorts` if Harbor uses a custom port).

## Configuration

| Variable | Required | Description |
| --- | --- | --- |
| `HARBOR_URL` | yes | Harbor base URL (e.g. `https://harbor.example.com`). Its host (including port) filters which cluster images match. |
| `HARBOR_USERNAME` | yes | Harbor user or robot account |
| `HARBOR_PASSWORD` | yes | Password or robot token |
| `CLUSTER_NAME` | unless `LABEL_NAME` is set | Cluster identifier; manages global label `running-<name>` |
| `LABEL_NAME` | no | Custom Harbor global label name; overrides `running-<CLUSTER_NAME>` (and makes `CLUSTER_NAME` optional) |
| `POD_PHASES` | no | Comma-separated phases (`Pending`, `Running`, `Succeeded`, `Failed`, `Unknown`), case-insensitive. Unset: all pods count, including completed Jobs until deleted. |
| `DRY_RUN` | no | `true` logs planned label changes without writing to Harbor (`harborLabeler.dryRun` in Helm). |

### Common Helm options

- **Dry run:** `harborLabeler.dryRun: true`
- **Custom CA certificates:** for Harbor behind an internal CA, enable
  `harborLabeler.customCAs` and provide inline `certificates`, an existing
  `configMap`, or an existing `secret`:
  ```yaml
  harborLabeler:
    customCAs:
      enabled: true
      configMap: "my-harbor-ca" # or secret: "..." or certificates: { harbor-ca.crt: ... }
  ```
- **Prometheus alerting:** on clusters with `prometheus-operator` and
  `kube-state-metrics`, enable `monitoring.enabled: true` (and set
  `monitoring.additionalLabels` to match your Prometheus rule selector) to
  ship `HarborLabelerJobFailed` and `HarborLabelerNoRecentSuccess` alerts.

## Using the label in Harbor

Checked against Harbor 2.13+:

| Harbor feature | Supports label filter |
| --- | --- |
| Artifact list & search (UI and API) | yes |
| CVE / scan data export | yes |
| Replication rules | yes |
| P2P preheat policies | yes |
| Tag retention rules | no |
| Immutable tag rules | no |
| Garbage collection | no |

- **Scoped CVE export:** in a project, choose **Export CVEs** and select one or
  more `running-<cluster>` labels (or `POST /api/v2.0/export/cve` with label
  IDs from `GET /api/v2.0/labels?scope=g`).
- **Retention & cleanup:** cross-check retention dry runs against `running-*`
  artifacts, or query `q=labels=(<id>)` in custom cleanup scripts to skip them.
- **Replication / preheat:** filter replication rules or preheat policies by
  `running-<cluster>` to mirror or distribute only live workloads.

## Troubleshooting

- **`found 0 unique running images` (non-zero exit):** the safety guard aborted
  the run. Check that the registry host (including port) in
  `kubectl get pod ... -o jsonpath='{.status.containerStatuses[*].imageID}'`
  (or `spec.containers[*].image`) matches `HARBOR_URL`, and that `POD_PHASES`
  isn't filtering everything out.
- **Labeled artifacts still deleted:** Harbor retention and GC ignore labels;
  use labels for CVE exports, dry-run reviews, or label-aware cleanup scripts.

## Development

```bash
nix develop                 # go, gopls, kind, kubectl, helm
go test ./...               # unit tests (no cluster or Harbor needed)
nix fmt                     # format Go, Nix, YAML, Markdown
nix flake check             # formatting, unit tests, binary, OCI image, helm checks
nix develop -c ./e2e/run.sh # full e2e (kind + Harbor + chart; Linux + docker)
```

Releases are triggered by bumping `version` in `nix/package.nix` on `main`
(after e2e passes, CI publishes the container image, Helm chart, and GitHub
release). See [e2e/README.md](e2e/README.md) for the e2e suite and
[docs/DECISIONS.md](docs/DECISIONS.md) for design decisions.

## License

MIT
