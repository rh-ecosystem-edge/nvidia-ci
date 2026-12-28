"""Default NNO periodic jobs for reports and run pages."""

NNO_SIGNED_PERIODIC_JOB = "periodic-ci-rh-ecosystem-edge-nvidia-ci-main-doca2-nno-signed-auto"

NNO_PERIODIC_JOBS = (
    "periodic-ci-rh-ecosystem-edge-nvidia-ci-main-doca2-nno-e2e",
    "periodic-ci-rh-ecosystem-edge-nvidia-ci-main-nno-5.0-nno-e2e",
    "periodic-ci-rh-ecosystem-edge-nvidia-ci-main-nno-4.21-nno-e2e",
    "periodic-ci-rh-ecosystem-edge-nvidia-ci-main-nno-4.20-nno-e2e",
    "periodic-ci-rh-ecosystem-edge-nvidia-ci-main-nno-4.19-nno-e2e",
    "periodic-ci-rh-ecosystem-edge-nvidia-ci-main-nno-4.20-maintenance-nno-e2e",
    NNO_SIGNED_PERIODIC_JOB,
)
