# AGENTS.md

This file provides guidance to AI tools when working with code in this repository.

## Project overview

Golang + Ginkgo automation/CI framework for testing NVIDIA GPU Operator and Network Operator on OpenShift Container Platform (OCP >= 4.12). Tests run against a pre-installed OCP cluster via `KUBECONFIG`.

## AI agent workflow

For planning or delivering NVIDIA feature verification and automation, start with [docs/feature-verification-workflow.md](docs/feature-verification-workflow.md). The `nvidia-verification` skill is the main coordinator; invoke a phase skill directly only when its phase and scope are already clear. This file remains the authority for repository-specific commands, layout, and test mechanics; the workflow links here instead of duplicating them.

AI agents must give every commit subject and pull-request title one of these prefixes:

- `<PROJECT>-<number>: <description>`
- `NO-JIRA: <description>`

Dependabot and `github-actions` bot users are exempt from this rule.

## Companion CI repository

The Prow jobs that run this repository live in the separate upstream repository [`openshift/release`](https://github.com/openshift/release). Use the companion repository when work may affect test suite names, labels, commands, dependencies, `TEST_FEATURES`, `TEST_LABELS`, Ginkgo labels, `scripts/test-runner.sh`, `make run-tests`, test images, OpenShift versions, branch variants, job scheduling, Prow, ci-operator, presubmits, or periodics.

The source configuration is authoritative at [`ci-operator/config/rh-ecosystem-edge/nvidia-ci`](https://github.com/openshift/release/tree/main/ci-operator/config/rh-ecosystem-edge/nvidia-ci). Generated jobs live at [`ci-operator/jobs/rh-ecosystem-edge/nvidia-ci`](https://github.com/openshift/release/tree/main/ci-operator/jobs/rh-ecosystem-edge/nvidia-ci).

Look for a local checkout in this order:

1. `../openshift-release`
2. `../release`

Do not search for other paths. If neither checkout exists, tell the user:

> For read-only work, clone upstream with:
> `git clone https://github.com/openshift/release.git ../openshift-release`
>
> For write access, clone your fork to `../openshift-release`, or provide its URL.

Treat a local checkout as external context, not as part of this repository. Inspect only the relevant source configuration, generated job files, and root `AGENTS.md`. Do not scan the rest of `openshift/release`.

Do not assume that a local checkout is current. Before using it, check its
branch, working-tree status, and HEAD commit. Include untracked files in the
status check. Compare HEAD with upstream `main` using a read-only remote
query. Do not fetch or change the checkout to perform this check.

If the checkout is stale, dirty, on another branch, or its currentness cannot
be verified, explain its state and ask the user to choose one option:

- Review the existing checkout in place.
- Refresh it to upstream `main`.
- Use GitHub for read-only work.

If the user selects in-place review, use the checkout as it is. This choice
does not authorize branch operations or changes to the checkout.

If the user selects refresh, describe the exact operations and their effects,
then obtain explicit approval before running them. Do not discard, overwrite,
or stash local changes or remove files without separate explicit approval
that identifies the affected data and explains the consequences. If the user
does not approve the operations, leave the checkout unchanged and ask them
to select another option.

For any other branch operation, obtain explicit approval for the proposed
operation before running it. Do not require a branch operation for in-place
review.

For read-only work, use GitHub when no local checkout exists or the user
selects GitHub:

- Source configuration: https://github.com/openshift/release/tree/main/ci-operator/config/rh-ecosystem-edge/nvidia-ci
- Generated jobs: https://github.com/openshift/release/tree/main/ci-operator/jobs/rh-ecosystem-edge/nvidia-ci
- Nested agent instructions: https://raw.githubusercontent.com/openshift/release/main/ci-operator/config/rh-ecosystem-edge/nvidia-ci/AGENTS.md
- Raw files: https://raw.githubusercontent.com/openshift/release/main/<path>

Before you use or change the companion configuration, read the nested `AGENTS.md` in `ci-operator/config/rh-ecosystem-edge/nvidia-ci`.

Change only files under `ci-operator/config/rh-ecosystem-edge/nvidia-ci`. Do not change files under `ci-operator/jobs/rh-ecosystem-edge/nvidia-ci` by hand. Run `make update` in the `openshift/release` checkout after you change source configuration. Commit the source and generated changes together.

For edits, use a writable fork. If the local checkout points to the upstream repository or does not allow writes, ask the user for a fork or approval to continue.

## Common commands

```bash
# Lint (downloads golangci-lint v2 if needed)
make lint

# Vet
make vet

# Both lint + vet
make verify

# Unit tests (all packages)
make unit-test

# Unit tests (specific package)
make unit-test TEST=pkg/nodes

# Python lint
make python-lint

# Python unit tests
make python-unit-test

# All Python validation
make python-validation

# Run integration/e2e tests (requires OCP cluster + env vars)
make run-tests              # uses scripts/test-runner.sh
make run-mig-tests          # MIG-specific tests

# Update dependencies
make deps-update            # go mod tidy && go mod vendor

# Generate mocks
make generate               # runs mockgen + go generate

# Build container image
make build-container-image  # podman build
```

## Error handling

- Treat failure as part of a function or command contract. Before you write a call, decide what failure means to callers.
- Preserve the true outcome of an operation. Do not replace an error with empty data, fake success, or silent continuation.
- Give each error one owner. The owner either handles the error or propagates it to a caller that can handle it.
- Handle an error only at the first boundary where handling can change the outcome. Do not handle the same error again at another layer.
- Meaningful handling changes the outcome or ends the flow with actionable information. Retry, declared fallback, and terminal user-visible error are examples.
- Do not treat logging as error handling. Logging may support an error report, but it does not complete handling.
- Preserve the useful information in the original error. Wrap or translate an error only when the new error adds context.
- Never include secrets in error text.
- Distinguish expected operational conditions from bugs and invalid states. Handle expected conditions. Let bugs and invalid states fail.
- If a design permits partial success, identify that state explicitly. Do not hide a failed subtask inside a successful result.
- Do not let cleanup mask the primary error. Preserve important cleanup failures separately, for example by joining errors.
- Never copy a bad pattern because nearby code uses it. When you edit an error flow, fix violations in that flow. Do not make an unrelated refactor.

## Running tests

Tests are Ginkgo suites under `tests/`. The test-runner script (`scripts/test-runner.sh`) wraps ginkgo with env-var-driven configuration:

- **`TEST_FEATURES`** (required): comma-separated subdirectory names under `tests/` (e.g. `nvidiagpu`, `mps`, `mig`, `nvidianetwork`, `timeslicing`, `dra`)
- **`TEST_LABELS`**: Ginkgo label filter (e.g. `'nvidia-ci,gpu'`, `'deploy || rdma-legacy-sriov'`)
- **`KUBECONFIG`**: path to cluster kubeconfig
- **`NVIDIAGPU_CLEANUP`**: set to `false` when chaining test suites (e.g. deploy GPU Operator first, then run MPS/MIG/timeslicing tests on the same cluster)

Pass ginkgo CLI parameters via `ARGS`: `make run-tests ARGS="-- --single.mig.profile=1"`

## GPU Operator version-update test selection

The GPU Operator version updater calculates which Prow jobs should run. Version JSON files store the previous state needed to detect changes; they are not inventories that must be preserved, backfilled, or expanded.

Only the latest two GPU Operator channels are eligible for new tests. Historical channels do not trigger tests and are not reintroduced. When catalog checking is enabled, a new GPU Operator version must be available in at least one active OpenShift operator catalog before it is tracked.

Test selection follows the configured OpenShift support matrix. Active OpenShift versions use the latest two GPU Operator channels, while maintenance versions use their configured pinned GPU Operator channels. All verification variants use these same rules; variant-specific behavior comes only from configuration.

When reasoning about which tests should run, derive the answer from current version changes and the selection rules above rather than from historical entries in a version JSON file.

## Architecture

### Package layout

- **`internal/inittools/`**: Package-level `init()` that creates the API client (`APIClient`) and loads config (`GeneralConfig`). Import with dot-import to get these globals. All test files under `tests/` import this.
- **`internal/config/`**: `GeneralConfig` struct, populated from `default.yaml` + env vars via `envconfig`. Controls report paths, verbosity, dry-run, node labels.
- **`internal/tsparams/`**: Test suite parameters: labels, namespaces to dump, CRDs to dump. Separate vars files per feature (GPU, network, MPS, MIG, timeslicing).
- **`internal/gpuparams/`, `internal/networkparams/`**: Label constants and feature-specific env-var-driven config structs.
- **`internal/`** (other packages): Test helpers for specific features: `deploy/`, `check/`, `get/`, `wait/`, `gpuburn/`, `mps/`, `rdma/`, `timeslicing/`, `dra/`, `helm/`, `testworkloads/`, `reporter/`.
- **`pkg/`**: Reusable Kubernetes resource wrappers: `clients/`, `pod/`, `namespace/`, `deployment/`, `nodes/`, `machine/`, `configmap/`, `olm/`, `nfd/`, `nvidiagpu/`, `nvidianetwork/`, `mig/`, `operatorconfig/`.
- **`tests/`**: Ginkgo test suites. Each subdirectory has a `*_suite_test.go` (test runner + reporter setup) and `*_test.go` files. Test suites: `nvidiagpu`, `nvidianetwork`, `mps`, `mig`, `timeslicing`, `dra/` (with `gpuallocation` and `computedomain` sub-suites), `dummy`.
- **`.github/scripts/dpf_dashboard/`**: Python scripts for generating the Red Hat OpenShift DPF CI dashboard. Fetches periodic job results from GCS, accumulates in `dpf_matrix.json`, and generates `dpf_matrix.html`. Configured via `versions.json`.
- **`mcp/prow-analyzer/`**: Python MCP server for analyzing Prow CI job results (separate from the Go codebase).

### Key patterns

- **API client**: `pkg/clients.Settings` wraps multiple Kubernetes/OpenShift typed clients plus a controller-runtime client. Custom CRD schemes (GPU Operator, Network Operator, DRA, NFD) are registered in `SetScheme()`.
- **Config via env vars**: Test parameters are loaded from environment variables using `envconfig` tags (see `internal/nvidiagpuconfig/`, `internal/nvidianetworkconfig/`, `internal/nfd/`).
- **Test labels**: Tests use Ginkgo labels for selective execution. Common labels: `nvidia-ci`, `gpu`, `nno`, `mps`, `mig`, `single-mig`, `mixed-mig`, `timeslicing`, `deploy`, `cleanup`, `operator-upgrade`, `rdma-legacy-sriov`, `rdma-shared-dev`.
- **Reporter**: `internal/reporter/` uses k8sreporter to dump namespace logs and CRDs on test failure. Controlled by `DUMP_FAILED_TESTS` and `REPORTS_DUMP_DIR` env vars.

### Linting

golangci-lint v2 with config in `.golangci.yml`. Enabled linters beyond defaults: `decorder`, `exhaustive`, `goconst`, `importas`, `loggercheck`, `wastedassign`, `nolintlint`, `revive`. File naming enforced by revive's `filename-format` rule: `^[a-z][a-z0-9]*(_suite_test|_test|_linux|_darwin|_windows|_amd64|_arm64)?\.go$`.

### Dashboard local preview

When generating dashboard HTML locally for preview, copy `styles.css` from `gh-pages` into the output directory so the browser finds it:
```bash
git show upstream/gh-pages:styles.css > /tmp/styles.css
```
Then generate HTML into the same directory (`/tmp/`).

### Vendoring

Dependencies are vendored (`vendor/`). After adding or updating deps, run `make deps-update`.
