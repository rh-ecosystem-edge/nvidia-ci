# Export GO111MODULE=on to enable project to be built from within GOPATH/src
export GO111MODULE=on
include versions.env
GO_PACKAGES=$(shell go list ./... | grep -v vendor)
.PHONY: lint \
        python-lint \
        python-unit-test \
        python-validation \
        deps-update \
        vet \
        verify

.PHONY: help
help: ## Show available make targets
	@echo "Available targets:"
	@grep -hE '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | sort | awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-30s\033[0m %s\n", $$1, $$2}'

.PHONY: mockgen
mockgen: ## Install mockgen locally.
	go install go.uber.org/mock/mockgen@v0.6.0

.PHONY: generate
generate: mockgen ## Generate code containing DeepCopy, DeepCopyInto, and DeepCopyObject method implementations.
	go generate ./...

vet: ## Run go vet on all packages
	go vet ${GO_PACKAGES}

lint: ## Run golangci-lint
	@echo "Running go lint"
	scripts/golangci-lint.sh

verify: lint vet ## Verify code quality
	@echo "All quality checks passed"

python-lint: ## Run Python lint checks
	scripts/python-validation.sh lint

python-unit-test: ## Run Python unit tests
	scripts/python-validation.sh unit-test

python-validation: ## Run all Python validation
	scripts/python-validation.sh all
deps-update: ## Update dependencies (go mod tidy and vendor)
	go mod tidy && \
	go mod vendor

install-ginkgo: ## Install ginkgo test framework
	scripts/install-ginkgo.sh

install-oc: ## Install OpenShift CLI
	curl -sL "https://mirror.openshift.com/pub/openshift-v4/clients/ocp/stable-$(OC_VERSION)/openshift-client-linux.tar.gz" | tar xzf - -C /usr/local/bin oc

install-operator-sdk: ## Install Operator SDK
	curl -fsSL "https://github.com/operator-framework/operator-sdk/releases/download/$(OPERATOR_SDK_VERSION)/operator-sdk_linux_amd64" -o /usr/local/bin/operator-sdk
	chmod +x /usr/local/bin/operator-sdk

install-regctl: ## Install regctl
	curl -fsSL "https://github.com/regclient/regclient/releases/download/$(REGCTL_VERSION)/regctl-linux-amd64" -o /usr/local/bin/regctl
	chmod +x /usr/local/bin/regctl

build-container-image: ## Build container image
	@echo "Building container image"
	podman build --build-arg GO_VERSION=$(GO_VERSION) -t nvidiagpu:latest -f Containerfile

install: deps-update install-ginkgo ## Install dependencies
	@echo "Installing needed dependencies"

TEST ?= ...

.PHONY: unit-test
unit-test: ## Run unit tests (use TEST=path to specify)
	go test github.com/rh-ecosystem-edge/nvidia-ci/$(TEST)

get-gpu-operator-must-gather: ## Download GPU operator must-gather script
	test -s scripts/gpu-operator-must-gather.sh || (\
    	SCRIPT_URL="https://raw.githubusercontent.com/NVIDIA/gpu-operator/$(GPU_OPERATOR_MUST_GATHER_VERSION)/hack/must-gather.sh" && \
    	if ! curl -SsLf -o scripts/gpu-operator-must-gather.sh $$SCRIPT_URL; then \
    		echo "Failed to download must-gather script" >&2; \
    		exit 1; \
    	fi && \
    	chmod +x scripts/gpu-operator-must-gather.sh \
    )

get-nfd-must-gather: ## Download NFD must-gather script
	test -s scripts/nfd-must-gather.sh || (\
		SCRIPT_URL="https://raw.githubusercontent.com/openshift/cluster-nfd-operator/refs/heads/release-$(OC_VERSION)/must-gather/gather" && \
		if ! curl -SsLf -o scripts/nfd-must-gather.sh $$SCRIPT_URL; then \
			echo "Failed to download NFD must-gather script" >&2; \
			exit 1; \
		fi && \
		chmod +x scripts/nfd-must-gather.sh \
	)

ifneq ($(strip $(value TEST_ENV_FILE)),)
ifneq ($(filter run-mig-tests,$(MAKECMDGOALS)),)
$(error TEST_ENV_FILE requires make run-tests. Use TEST_FEATURES=mig in the file)
endif
ifneq ($(and $(filter run-tests,$(MAKECMDGOALS)),$(strip $(value ARGS))),)
$(error ARGS cannot be used with TEST_ENV_FILE. Put suite flags in TEST_ARGS in the file)
endif
endif

run-tests: get-gpu-operator-must-gather get-nfd-must-gather ## Run test suite
	@echo "Executing nvidiagpu test-runner script"
ifeq ($(strip $(value TEST_ENV_FILE)),)
	scripts/test-runner.sh $(ARGS)
else
	scripts/test-runner.sh
endif

.PHONY: cleanup-nno-drivers
cleanup-nno-drivers: ## Remove RDMA workloads and stop GPU/OFED drivers before switching driver images (requires KUBECONFIG)
	$(MAKE) run-tests TEST_ENV_FILE= TEST_FEATURES=nvidianetwork TEST_LABELS=cleanup-nno-drivers \
		NVIDIANETWORK_CLEANUP_DRIVERS_ONLY=true NVIDIANETWORK_SUBSCRIPTION_CHANNEL=

run-mig-tests: get-gpu-operator-must-gather get-nfd-must-gather
	@echo "Executing mig-tests runner script"
	scripts/mig-tests.sh $(ARGS)

test-bm-arm-deployment: ## Test bare-metal ARM deployment
	/bin/bash tests/gpu-operator-arm-bm/uninstall-gpu-operator.sh
	/bin/bash tests/gpu-operator-arm-bm/install-gpu-operator.sh
	/bin/bash tests/gpu-operator-arm-bm/areweok.sh

MANIFEST_DIR ?= manifests/nno
WAIT_FOR_WORKER_MCP ?= true

.PHONY: apply-manifests
apply-manifests: ## Apply YAML manifests under MANIFEST_DIR to the cluster, waiting for the worker MachineConfigPool to roll out after each file (requires KUBECONFIG)
	MANIFEST_DIR=$(MANIFEST_DIR) WAIT_FOR_WORKER_MCP=$(WAIT_FOR_WORKER_MCP) scripts/apply-manifests.sh apply

.PHONY: delete-manifests
delete-manifests: ## Delete YAML manifests under MANIFEST_DIR from the cluster (requires KUBECONFIG)
	MANIFEST_DIR=$(MANIFEST_DIR) scripts/apply-manifests.sh delete
