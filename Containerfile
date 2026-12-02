# Use /opt/app-root for OpenShift compatibility
ARG OC_VERSION=4.21
ARG OPERATOR_SDK_VERSION=v1.42.0
ARG GO_TOOLSET_VERSION=1.25.5

FROM quay.io/openshift/origin-cli:${OC_VERSION} as oc-cli

FROM quay.io/operator-framework/operator-sdk:${OPERATOR_SDK_VERSION} as operator-sdk

FROM ghcr.io/regclient/regctl:v0.11.6@sha256:db2e5f3a5de80b24d53fea5af9edf7021a53f2689f1e166ef2f0e200dad4fb3a as regctl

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

RUN make install-ginkgo

COPY --chown=1001:0 internal/testconfig/ ./internal/testconfig/
COPY --chown=1001:0 cmd/testconfig/ ./cmd/testconfig/
RUN go build -o "${GOPATH}/bin/nvidia-ci-test-config" ./cmd/testconfig

FROM registry.access.redhat.com/ubi9/go-toolset:${GO_TOOLSET_VERSION}

LABEL org.opencontainers.image.authors="Red Hat Ecosystem Engineering"

ARG APP_ROOT=/opt/app-root
ARG GOPATH=${APP_ROOT}/src/go
ARG WORKDIR=${APP_ROOT}/nvidia-ci
ARG ARTIFACT_DIR=${WORKDIR}/test-results
ARG OPENSHIFT_BUILD_COMMIT

USER root

# Copying binaries
COPY --from=oc-cli /usr/bin/oc /usr/bin/oc
COPY --from=operator-sdk /usr/local/bin/operator-sdk /usr/local/bin/operator-sdk
COPY --from=regctl /regctl /usr/local/bin/regctl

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
ENV TEST_CONFIG_REVISION="${OPENSHIFT_BUILD_COMMIT}"
ENV TEST_TRACE=true
ENV VERBOSE_LEVEL=100
ENV DUMP_FAILED_TESTS=true

WORKDIR ${WORKDIR}

RUN mkdir -p "${ARTIFACT_DIR}" && \
    chmod g=u "${WORKDIR}" && \
    chmod -R g=u "${ARTIFACT_DIR}"

COPY --from=ginkgo-builder --chmod=755 --chown=1001:0 "${GOPATH}/bin/ginkgo" "${GOPATH}/bin/ginkgo"
COPY --from=ginkgo-builder --chmod=755 --chown=1001:0 "${GOPATH}/bin/nvidia-ci-test-config" "${GOPATH}/bin/nvidia-ci-test-config"

# Cherry-pick artifacts to reduce image size
COPY --chown=1001:0 vendor/ ./vendor/
COPY --chown=1001:0 go.mod go.sum ./
COPY --chown=1001:0 Makefile ./
COPY --chown=1001:0 internal/ ./internal/
COPY --chown=1001:0 configs/ ./configs/
COPY --chown=1001:0 scripts/ ./scripts/
COPY --chown=1001:0 pkg/ ./pkg/
COPY --chown=1001:0 --chmod=775 tests/ ./tests/
COPY --chown=1001:0 manifests/ ./manifests/

RUN make get-gpu-operator-must-gather && \
    make get-nfd-must-gather

ENTRYPOINT ["bash"]
