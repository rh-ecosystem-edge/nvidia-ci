# Applied YAML artifacts

GPU and NNO Prow runs publish `operator-yaml.tar.gz`. The NNO reports link to the archive for individual builds. A downstream job can use the same URL for the selected build.

The root `index.json` lists steps in workflow order. Each step has an index with readable invocation names and exit codes. In an invocation, `applyOrder` lists accepted Kubernetes write requests in capture order. Each entry names its operation and provides a path relative to that step's directory when YAML is available. The `installations` section identifies Helm chart versions and their selected values or the bundle image passed to `operator-sdk`. Live policy and runtime observations appear under `snapshots`. Signed NNO also records the verified policy digest and the set of observed worker digests in `driverEvidence`.

Use the requested operation and preserve the test's readiness checks when reusing a file. Review entries with `labInputs`, `omittedSections`, or a missing file before applying them. Supply credentials and lab settings through the consumer's own configuration. Cluster provisioning and the shell-based NNO day-2 setup are prerequisites handled by the consuming job. The archive records accepted, allowlisted writes from the Go client, alongside the installation inputs and live evidence.
