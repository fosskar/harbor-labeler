# End-to-end tests

Real-infrastructure verification of harbor-labeler: a kind cluster with a
real Harbor (official helm chart) deployed inside it, real pods, the real
binary, and the real harbor-labeler helm chart running in-cluster.

```bash
nix develop -c ./e2e/run.sh                # from repo root
KEEP_CLUSTER=1 nix develop -c ./e2e/run.sh # keep cluster for debugging
```

Needs docker and nix; Linux only (the host must reach the kind node's
docker-network IP directly). First run pulls Harbor images (~10 min); warm
runs finish in ~3 min.

## Scenario

`e2e/run.sh` provisions kind + Harbor + the suspended `harbor-labeler` chart
release, then runs `go test -tags e2e ./e2e/...` with ordered subtests:

1. **setup** — starts `pod-a` and `pod-b` (distinct digests).
1. **attach** — runs the binary; both artifacts receive `running-e2e-kind`.
1. **detach** — deletes `pod-a`, reruns; `app-a` is unlabeled, `app-b` keeps
   its label.
1. **safety guard** — deletes `pod-b`, reruns; exits non-zero and leaves
   `app-b`'s label untouched.
1. **chart run** — recreates `pod-a`, triggers a Job from the installed
   CronJob; verifies in-cluster SA auth, RBAC, NetworkPolicy, and the OCI
   image by labeling `app-a` and detaching stale `app-b`.
1. **same-digest promotion** — runs `pod-promoted` (same digest as `app-a`);
   verifies spec-aware discovery labels `app-promoted` regardless of
   containerd digest dedup.

## Not covered here

- **CronJob schedule firing** — the chart is installed with
  `harborLabeler.suspend=true` and the test creates a Job from the CronJob
  template.
- **Custom CA TLS mounts** — all three `customCAs` chart variants
  (`configMap`, `secret`, inline `certificates`) and `SSL_CERT_DIR` wiring
  are verified via `helm template` in `nix flake check`.
- **Pagination scale** — covered by unit tests.
