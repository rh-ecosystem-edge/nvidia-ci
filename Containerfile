# Use /opt/app-root for OpenShift compatibility
# NOTE: Keep GO_TOOLSET_VERSION ARG default in sync with versions.env;
# other tool versions are read from versions.env at build time.
ARG GO_TOOLSET_VERSION=1.26.10

FROM registry.access.redhat.com/ubi9/go-toolset:${GO_TOOLSET_VERSION} as ginkgo-builder

USER 1001

ARG APP_ROOT=/opt/app-root
ARG GOPATH=${APP_ROOT}/src/go

ENV GOCACHE=/tmp/go-cache/
ENV GOPATH="${GOPATH}"

RUN echo "GOPATH: ${GOPATH}"

WORKDIR ${APP_ROOT}

COPY --chown=1001:0 vendor/ ./vendor/
COPY --chown=1001:0 go.mod go.sum ./
COPY --chown=1001:0 Makefile ./
COPY --chown=1001:0 scripts/install-ginkgo.sh ./scripts/install-ginkgo.sh
COPY --chown=1001:0 versions.env ./

RUN make install-ginkgo

FROM registry.access.redhat.com/ubi9/go-toolset:${GO_TOOLSET_VERSION}

LABEL org.opencontainers.image.authors="Red Hat Ecosystem Engineering"

ARG APP_ROOT=/opt/app-root
ARG GOPATH=${APP_ROOT}/src/go
ARG WORKDIR=${APP_ROOT}/nvidia-ci
ARG ARTIFACT_DIR=${WORKDIR}/test-results

USER root

# Copy versions.env early so the download RUN can source it
COPY versions.env ./

# Download tool binaries (versions from versions.env)
RUN . ./versions.env && \
    curl -sL "https://mirror.openshift.com/pub/openshift-v4/clients/ocp/stable-${OC_VERSION}/openshift-client-linux.tar.gz" | tar xzf - -C /usr/local/bin oc && \
    curl -sL "https://github.com/operator-framework/operator-sdk/releases/download/${OPERATOR_SDK_VERSION}/operator-sdk_linux_amd64" -o /usr/local/bin/operator-sdk && chmod +x /usr/local/bin/operator-sdk && \
    curl -sL "https://github.com/regclient/regclient/releases/download/${REGCTL_VERSION}/regctl-linux-amd64" -o /usr/local/bin/regctl && chmod +x /usr/local/bin/regctl

# Install dependencies combined into single layer to reduce image size
RUN dnf install -y jq gettext skopeo && \
    dnf clean all && \
    rm -rf /var/cache/dnf /var/cache/yum

# Switch to non-root user (default user in base image)
# All subsequent operations run as this user, following OpenShift best practices
USER 1001

ENV GOCACHE=/tmp/go-cache/
ENV PATH="${PATH}:${GOPATH}/bin"

# Defaults we want the image to run with, can be overridden
ENV ARTIFACT_DIR="${ARTIFACT_DIR}"
ENV TEST_TRACE=true
ENV VERBOSE_LEVEL=100
ENV DUMP_FAILED_TESTS=true

WORKDIR ${WORKDIR}

RUN mkdir -p "${ARTIFACT_DIR}" && \
    chmod g=u "${WORKDIR}" && \
    chmod -R g=u "${ARTIFACT_DIR}"

COPY --from=ginkgo-builder --chmod=755 --chown=1001:0 "${GOPATH}/bin/ginkgo" "${GOPATH}/bin/ginkgo"

# Cherry-pick artifacts to reduce image size
COPY --chown=1001:0 vendor/ ./vendor/
COPY --chown=1001:0 go.mod go.sum ./
COPY --chown=1001:0 Makefile ./
COPY --chown=1001:0 versions.env ./
COPY --chown=1001:0 internal/ ./internal/
COPY --chown=1001:0 scripts/ ./scripts/
COPY --chown=1001:0 pkg/ ./pkg/
COPY --chown=1001:0 --chmod=775 tests/ ./tests/
COPY --chown=1001:0 manifests/ ./manifests/

RUN make get-gpu-operator-must-gather && \
    make get-nfd-must-gather

ENTRYPOINT ["bash"]
