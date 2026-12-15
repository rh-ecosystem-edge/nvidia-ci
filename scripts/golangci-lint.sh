#!/usr/bin/env bash

set -e
set -o pipefail

SCRIPTS_DIR="$(cd "$(dirname "$0")" && pwd)"
. "${SCRIPTS_DIR}/common.sh"
. "${SCRIPTS_DIR}/../versions.env"

LINT_DIR="$(go env GOPATH)/bin"
LINT_BIN="${LINT_DIR}/golangci-lint"
MARKER="/tmp/.golangci-lint-${GOLANGCI_LINT_VERSION}"

# This is required because the Openshift CI is running this test as a non-root
# user but within the / directory as the home directory, therefore, the linter
# won't have the permissions to create the `/.cache` directory.
export GOCACHE=/tmp
export GOLANGCI_LINT_CACHE=/tmp

# Install if marker for this version is missing
if [[ ! -f "${MARKER}" ]] || [[ ! -x "${LINT_BIN}" ]]; then
    echo "Installing golangci-lint v${GOLANGCI_LINT_VERSION}"
    curl -sSfL "https://raw.githubusercontent.com/golangci/golangci-lint/v${GOLANGCI_LINT_VERSION}/install.sh" \
        | sh -s -- -b "${LINT_DIR}" "v${GOLANGCI_LINT_VERSION}"
    touch "${MARKER}"
else
    echo "golangci-lint v${GOLANGCI_LINT_VERSION} already installed"
fi

echo "Running golangci-lint"
"${LINT_BIN}" run -v --timeout 10m
