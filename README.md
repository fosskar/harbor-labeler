# harbor-labeler

A Kubernetes CronJob that labels container images in [Harbor](https://goharbor.io/)
with a global label (default `running-<cluster>`, or any custom `LABEL_NAME`)
while pods in your cluster use them, and removes the label once they stop.

Harbor knows what it stores, not what your clusters run. `harbor-labeler`
tracks running digests per cluster so you can filter CVE exports and scope
Harbor replication, P2P preheat rules, or retention dry-run reviews to live
workloads.

> [!NOTE]
> Harbor labels are advisory. Built-in tag retention, immutable tag rules, and
> GC do not filter by label and will still delete labeled artifacts. See
> [Using the label in Harbor](#using-the-label-in-harbor).

## How it works

On each run, `harbor-labeler` lists pods across all namespaces and reads
kubelet-attested digests from `status.containerStatuses[].imageID` (and
`initContainerStatuses`). It filters them by `HARBOR_URL`'s host and port, then
reconciles the cluster's global label in Harbor:

- Matches by digest, never tag. Each digest is attributed to both the kubelet's
  repository and the container's `spec.image` repository to handle containerd
  digest deduplication.
- Multi-cluster safe: each cluster touches only its own `running-<CLUSTER_NAME>`
  label.
- Zero-images safety guard: if pod discovery returns zero matching images, the
  run aborts before modifying Harbor so a misconfiguration cannot strip labels.
- Per-artifact error handling: individual failures are logged and aggregated
  while the rest of the run finishes, exiting non-zero at the end. `404`
  responses are skipped only on Harbor proxy-cache projects (`registry_id != 0`).

## Quick start

### 1. Create a Harbor system robot account

Grant these permissions:

- Global: `label` (`create`, `list`), `project` (`list`)
- Projects: `repository` (`list`), `artifact` (`list`), `artifact-label`
  (`create`, `delete`)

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
| `HARBOR_URL` | yes | Harbor base URL (such as `https://harbor.example.com`). Its host (including port) filters which cluster images match. |
| `HARBOR_USERNAME` | yes | Harbor user or robot account. |
| `HARBOR_PASSWORD` | yes | Password or robot token. |
| `CLUSTER_NAME` | unless `LABEL_NAME` is set | Cluster identifier. Manages global label `running-<name>`. |
| `LABEL_NAME` | no | Custom Harbor global label name. Overrides `running-<CLUSTER_NAME>` and makes `CLUSTER_NAME` optional. |
| `POD_PHASES` | no | Comma-separated phases (`Pending`, `Running`, `Succeeded`, `Failed`, `Unknown`), case-insensitive. When unset, all pods count, including completed Jobs until deleted. |
| `DRY_RUN` | no | `true` logs planned label changes without writing to Harbor (`harborLabeler.dryRun` in Helm). |

### Common Helm options

- Dry run: `harborLabeler.dryRun: true`.
- Custom CA certificates: enable `harborLabeler.customCAs` with inline
  `certificates`, an existing `configMap`, or an existing `secret`:
  ```yaml
  harborLabeler:
    customCAs:
      enabled: true
      configMap: "my-harbor-ca" # or secret: "..." or certificates: { harbor-ca.crt: ... }
  ```
- Prometheus alerting: with `prometheus-operator` and `kube-state-metrics`,
  enable `monitoring.enabled: true` (and set `monitoring.additionalLabels` to
  match your rule selector) for `HarborLabelerJobFailed` and
  `HarborLabelerNoRecentSuccess` alerts.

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

- Scoped CVE export: choose **Export CVEs** in a project and select
  `running-<cluster>` labels (or `POST /api/v2.0/export/cve` with label IDs
  from `GET /api/v2.0/labels?scope=g`).
- Retention and cleanup: cross-check retention dry runs against `running-*`
  artifacts, or query `q=labels=(<id>)` in custom cleanup scripts to skip them.
- Replication and preheat: filter replication rules or preheat policies by
  `running-<cluster>` to mirror or distribute only live workloads.

## Troubleshooting

- `found 0 unique running images` (non-zero exit): the safety guard aborted
  the run. Verify that the registry host (including port) in
  `kubectl get pod ... -o jsonpath='{.status.containerStatuses[*].imageID}'`
  (or `spec.containers[*].image`) matches `HARBOR_URL`, and that `POD_PHASES`
  is not filtering everything out.
- Labeled artifacts still deleted: Harbor retention and GC ignore labels. Use
  labels for CVE exports, dry-run reviews, or label-aware cleanup scripts.

## Development

```bash
nix develop                 # go, gopls, kind, kubectl, helm
go test ./...               # unit tests (no cluster or Harbor needed)
nix fmt                     # format Go, Nix, YAML, Markdown
nix flake check             # formatting, unit tests, binary, OCI image, helm checks
nix develop -c ./e2e/run.sh # full e2e (kind + Harbor + chart; Linux + docker)
```

Releases are triggered by bumping `version` in `nix/package.nix` on `main`.
See [e2e/README.md](e2e/README.md) for the e2e suite and
[docs/DECISIONS.md](docs/DECISIONS.md) for design decisions.

## License

[MIT](LICENSE)
