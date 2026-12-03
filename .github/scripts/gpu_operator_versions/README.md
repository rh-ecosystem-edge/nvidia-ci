# GPU Operator Versions Workflow

This workflow automates the process of checking for new versions of OpenShift and NVIDIA GPU Operator, updating version matrices, and triggering CI jobs.

## Overview

The version update automation is a chain of reusable workflow phases that pass a
typed JSON state artifact:

1. Detect raw OCP and GPU Operator versions, the development-bundle SHA, and tracked versions.
2. For signed/precompiled testing only, project raw OCP patches into an effective OCP map where an OCP patch is considered published only when both the OCP release and a matching precompiled GPU driver image exist.
3. Apply the standard diff, catalog, version-tracking, and test-selection rules to the raw map (standard flow) or effective map (signed flow).
4. Create the version-update pull request, comment the test commands, and create channel or configuration-warning alerts.

The standard and signed workflows are separate compositions of the same reusable
building blocks. The signed flow adds the driver-image filter phase and consumes
the filtered state artifact.

## Catalog Availability Checking

New GPU operator images may not immediately appear in all OpenShift operator catalogs. The workflow verifies catalog availability before tracking new versions.

### Behavior

- New GPU versions available in at least one active OCP catalog are tracked
- Versions not yet in any catalog are skipped and rechecked on the next run
- Tests are scheduled for all OCP versions with warnings where the operator is missing
- OCP version updates proceed independently of GPU catalog status

### Configuration

Environment variable `CHECK_CATALOG_AVAILABILITY`:
- `false` (default): Disable catalog checking - all new versions are tracked immediately
- `true`: Enable catalog checking - only versions available in OCP catalogs are tracked

**Note:** The automated CI workflow (`.github/workflows/update-versions.yaml`) sets this to `true` to ensure only catalog-available versions trigger tests.

### Manual Check

```bash
PYTHONPATH=.github/scripts python -m gpu_operator_versions.catalog_checker 25.10.1 4.20 4.19
```

## Configuration

The workflow requires a `settings.json` file that defines which OpenShift versions are in maintenance mode:

```json
{
  "openshift_support": {
    "4.12": {
      "status": "maintenance",
      "gpu_operator_versions": ["==25.3"]
    },
    "4.13": {
      "status": "maintenance",
      "gpu_operator_versions": ["==25.3"]
    }
  },
  "allowed_ocp_versions": ">=4.12"
}
```

**`gpu_operator_versions`** is a list of PEP 440 specifier strings with OR semantics:
- Use exact specifiers such as `["==25.3"]` for maintenance versions that are frozen to specific GPU Operator channels.
- Use constraints such as `[">=26.7"]` for active versions that cannot test older GPU Operator channels.

**Key behavior:**
- Configuration warnings are written to `<tests-file>.warnings` and surfaced in generated PRs and issues
- **Active versions** (unlisted or with `status` omitted):
  - Test with new GPU operator releases that match `gpu_operator_versions`, or all eligible releases when no constraint is configured
  - Test with GPU operator patch updates (if in latest 2)
  - Test with master bundle changes
- **Maintenance versions** (`status: "maintenance"`):
  - Only test when OpenShift gets a new patch, using GPU operator releases that match `gpu_operator_versions`
  - Do NOT test when GPU operators change (frozen configuration)
  - Do NOT test with master bundle changes
- Unlisted OpenShift versions are active by default; no fallback configuration is required
- Invalid statuses or specifiers fail the update before `versions.json` is changed

To move a version to maintenance mode, add it to `openshift_support` with status `"maintenance"` and specify exact GPU Operator specifiers.

`allowed_ocp_versions` is also a PEP 440 specifier. It is evaluated against the full OpenShift release version before the result is reduced to a minor-version key. Use ranges such as `>=4.20`, exact patches such as `==4.12.5`, or whole-minor specifiers such as `==4.12.*`.

## Signed/Precompiled Driver Testing

Regular and precompiled/signed driver updates run independently but follow the same version-change and test-selection rules. They differ only in workflow composition and configuration.

Both variants test the latest two GPU Operator channels. Historical channels are not retained and do not trigger new tests. Signed test commands use the `-signed` job suffix.

The signed workflow treats **OCP release + matching precompiled GPU driver** as the
publishable unit. It first projects the raw OCP map into an effective OCP map, then
applies exactly the same version-change and test-selection rules as the standard
workflow.

For each signed-active OCP minor, the projection step:

- Considers accepted patches newest-first, including the observed newest patch, the
  currently tracked patch, and older accepted patches.
- Resolves each candidate OCP payload and Driver Toolkit image.
- Reads the kernel and RHEL version from DTK labels.
- Selects `nvidia/gpu-driver-rhel9` or `nvidia/gpu-driver-rhel10`.
- Queries `registry.redhat.io` for matching precompiled driver tags.
- Selects the newest patch with an available driver.
- Omits the minor from the effective map if no candidate has a driver.
- Records ignored raw patches and their reasons in the state artifact.
- Writes structured alert records for an ignored newest raw patch.
- A reusable issue-synchronization action creates or updates a `missing-precompiled-driver`
  issue and closes it when that patch becomes available.

A successful lookup with no tags means the patch is not eligible. Registry
authentication, tool, OCP metadata, DTK metadata, or parsing failures fail the
workflow; they are never interpreted as missing drivers.

`signed_versions.json` tracks the **effective** OCP patch. If raw `4.22.23` has no
driver but `4.22.22` does, the effective map remains `4.22.22`. A GPU Operator or
development-bundle change is tested against the effective map, and only those
GPU-side versions advance. The next run naturally reconsiders raw `4.22.23`.

If no effective active OCP target exists, GPU Operator and development-bundle
changes generate no commands, do not advance their version keys, and create no PR.

### Exact patch propagation constraint

The current test command format identifies only an OCP minor, not the exact patch.
To test a fallback patch such as `4.22.22` rather than newest raw `4.22.23`, the
triggered Prow job must receive or honor the exact selected OCP patch. If existing
Prow jobs cannot do that, the external Prow/job configuration must be updated;
this workflow does not silently assume that a minor-level command selects the
fallback patch.

Regular updates are scheduled Monday through Thursday. Signed updates are scheduled Tuesday through Thursday and create their own pull requests.

Automatic update PRs carry a GPU Operator verification label:

- `gpu-operator-verification:standard` for regular updates
- `gpu-operator-verification:signed` for signed/precompiled updates

Standard and signed dashboards are generated by separate workflows. A pull request carrying both verification labels updates both dashboards.

## Data Sources

- **OpenShift versions**: Retrieved from OpenShift CI release streams API
- **GPU Operator versions**: Fetched from NVIDIA Container Registry and GitHub Container Registry
- **Version matrix**: Stored in `versions.json` (regular) and `signed_versions.json` (signed) and updated automatically
- **Support matrix**: Configured in `settings.json` (regular) and `signed_settings.json` (signed)

## Running the Workflow

### Prerequisites

Install dependencies:

```console
pip install -r .github/scripts/gpu_operator_versions/requirements.txt
```

### Manual Execution

The legacy single-process command remains available:

```console
PYTHONPATH=.github/scripts python -m gpu_operator_versions.update_versions
```

The workflow phases are also directly runnable:

```console
PYTHONPATH=.github/scripts python -m gpu_operator_versions.detect_versions
PYTHONPATH=.github/scripts python -m gpu_operator_versions.filter_driver_images
PYTHONPATH=.github/scripts python -m gpu_operator_versions.create_test_commands
```

The filter phase requires `oc`, `skopeo`, registry authentication, and a GitHub token.

### Environment Variables

The workflow supports several environment variables:
- `VERSION_FILE_PATH` - Path to versions.json file (Required)
- `TEST_TO_TRIGGER_FILE_PATH` - Path to generated test commands file (Required)
- `SETTINGS_FILE_PATH` - Path to settings.json (Optional, defaults to same directory)
- `TEST_COMMAND_SUFFIX` - Suffix appended to test command job names, e.g., `-signed` (Optional, defaults to empty)
- `CHECK_CATALOG_AVAILABILITY` - Enable catalog availability checking (Optional, defaults to `false`)
- `GH_AUTH_TOKEN` - GitHub authentication token used by existing version APIs (Optional)
- `REQUEST_TIMEOUT_SECONDS` - Request timeout in seconds (Optional, defaults to 30)
- `SOURCE_COMMIT` - Immutable commit recorded in the pipeline state (Required by `detect_versions`)
- `VERSION_STATE_PATH` - Version-state artifact path (Defaults to `version_state.json`)
- `GPU_PREFLIGHT_ARCHITECTURE` - Architecture for signed driver checks (Defaults to `amd64`)
- `REGISTRY_AUTH_FILE` - Red Hat registry Docker config used by `oc` and `skopeo`
- `ISSUE_RECORDS_PATH` - Generic issue-record output path (Defaults to `issue_records.json`)

### Running Tests

First, make sure `pytest` is installed. Then, run:

```console
PYTHONPATH=.github/scripts python -m pytest .github/scripts/gpu_operator_versions/tests/ -v
```

## GitHub Actions Integration

- **Regular updates**: Scheduled nightly Monday through Thursday (`.github/workflows/update-versions.yaml`)
- **Signed updates**: Scheduled nightly Tuesday through Thursday (`.github/workflows/update-versions-signed.yaml`)
- **Reusable phases**: `detect-versions.reusable.yaml`, `filter-driver-images.reusable.yaml`, `create-test-commands.reusable.yaml`, and `create-version-pr.reusable.yaml`
- **Manual**: Either top-level workflow can be triggered manually via GitHub Actions workflow dispatch
- **Dashboard routing**: Automatic PR labels select the matching standard or signed dashboard; manual dashboard runs can update all, standard, or signed data
