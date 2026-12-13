#!/usr/bin/env bash

set -e

. "$(dirname "$0")"/common.sh
. "$(dirname "$0")"/../versions.env

# This is required because the Openshift CI is running this test as a non-root
# user but whitin the / directory as the home directory, therefore, the linter
# won't have the permissions to create the `/.cache` directory.
export GOCACHE=/tmp
export GOLANGCI_LINT_CACHE=/tmp

INSTALL_DIR="$(go env GOPATH)/bin"
MARKER="${INSTALL_DIR}/golangci-lint.version"

# Install if version marker doesn't match
if [[ -f "${MARKER}" ]] && [[ "$(cat "${MARKER}")" == "${GOLANGCI_LINT_VERSION}" ]]; then
    echo "golangci-lint ${GOLANGCI_LINT_VERSION} already installed"
else
    echo "Installing golangci-lint ${GOLANGCI_LINT_VERSION}"
    curl -sSfL "https://raw.githubusercontent.com/golangci/golangci-lint/v${GOLANGCI_LINT_VERSION}/install.sh" | sh -s -- -b "${INSTALL_DIR}" "v${GOLANGCI_LINT_VERSION}"
    echo "${GOLANGCI_LINT_VERSION}" > "${MARKER}"
fi

# Run from known location
"${INSTALL_DIR}/golangci-lint" run -v --timeout 10m
