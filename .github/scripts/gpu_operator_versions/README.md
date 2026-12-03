# GPU Operator Versions Workflow

This workflow automates the process of checking for new versions of OpenShift and NVIDIA GPU Operator, updating version matrices, and triggering CI jobs.

## Overview

The version update automation:
- Fetches the latest OpenShift release versions from the official API
- Retrieves NVIDIA GPU Operator versions from container registries
- Validates GPU operator availability in OpenShift catalogs before triggering tests
- Updates the version matrix in `versions.json`
- Updates the signed/precompiled version matrix in `signed_versions.json`
- Generates test commands based on the support matrix in `settings.json` and `signed_settings.json`
- Creates pull requests with version updates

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

Regular and precompiled/signed driver updates run independently but follow the same version-change and test-selection rules. They differ only in configuration.

Both variants test the latest two GPU Operator channels. Historical channels are not retained and do not trigger new tests. Signed test commands use the `-signed` job suffix and only include OpenShift versions for which signed CI jobs exist.

Regular updates are scheduled Monday through Thursday. Signed updates are scheduled Tuesday through Thursday and create their own pull requests.

Before updating the signed matrix, the signed workflow checks each active OpenShift patch for a matching precompiled GPU driver image:

- The OpenShift release payload provides the Driver Toolkit image.
- Driver Toolkit labels provide the kernel and RHEL version.
- The matching Red Hat registry driver repository is checked for a compatible tag.
- A successful registry lookup with no matching tags is an ordinary “not available” result.
- Registry authentication, tool, OpenShift metadata, Driver Toolkit metadata, and parsing failures fail the workflow.
- If the newest patch is unavailable, the workflow selects the newest available older patch and records the newest patch as delayed.
- A week-scoped aggregate GitHub issue tracks delayed raw patches. It is updated when that week’s delayed set changes; all open delayed-driver issues are closed when every newest patch has a matching image.
- Expected delay notifications are separate from the workflow-failure notification.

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

Run the version update process:

```console
PYTHONPATH=.github/scripts python -m gpu_operator_versions.update_versions
```

### Environment Variables

The workflow supports several environment variables:
- `VERSION_FILE_PATH` - Path to versions.json file (Required)
- `TEST_TO_TRIGGER_FILE_PATH` - Path to generated test commands file (Required)
- `SETTINGS_FILE_PATH` - Path to settings.json (Optional, defaults to same directory)
- `TEST_COMMAND_SUFFIX` - Suffix appended to test command job names, e.g., `-signed` (Optional, defaults to empty)
- `CHECK_CATALOG_AVAILABILITY` - Enable catalog availability checking (Optional, defaults to `false`)
- `GH_AUTH_TOKEN` - GitHub authentication token (Optional)

### Running Tests

First, make sure `pytest` is installed. Then, run:

```console
PYTHONPATH=.github/scripts python -m pytest .github/scripts/gpu_operator_versions/tests/ -v
```

## GitHub Actions Integration

- **Regular updates**: Scheduled nightly Monday through Thursday (`.github/workflows/update-versions.yaml`)
- **Signed updates**: Scheduled nightly Tuesday through Thursday (`.github/workflows/update-versions-signed.yaml`) and use the shared reusable workflow
- **Manual**: Either workflow can be triggered manually via GitHub Actions workflow dispatch
- **Dashboard routing**: Automatic PR labels select the matching standard or signed dashboard; manual dashboard runs can update all, standard, or signed data