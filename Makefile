# One entry point for developers and CI. `make help` lists the targets.
#
# Every kubectl and helm call below names the kube context of the local k3d
# cluster (KUBE_CONTEXT) instead of using whatever context is current, so
# `make deploy` cannot land on another cluster by accident. The policy script
# uses the current context; `make policy` refuses to run unless it is that one.

SHELL := bash
.SHELLFLAGS := -euo pipefail -c
.DEFAULT_GOAL := help
MAKEFLAGS += --no-builtin-rules
.SUFFIXES:

# ---------------------------------------------------------------------------
# Pinned versions
# ---------------------------------------------------------------------------
K3S_IMAGE         ?= rancher/k3s:v1.32.5-k3s1
DAPR_VERSION      ?= 1.19.3
STRIMZI_VERSION   ?= 1.4.0
CNPG_VERSION      ?= 0.30.0
KEYCLOAK_VERSION  ?= 26.8.3
ENVOY_GW_VERSION  ?= 1.10.1
# The service chart renders ScaledObjects, Rollouts and PodMonitors with the
# dev values, so their controllers and CRDs are part of the local platform.
KEDA_VERSION          ?= 2.21.2
ARGO_ROLLOUTS_VERSION ?= 2.44.1
PROM_STACK_VERSION    ?= 96.3.0
KUBECONFORM_VERSION ?= v0.8.0
PYTEST_VERSION    ?= 9.2.0

# ---------------------------------------------------------------------------
# Chart sources (override to install from a local path or a mirror)
# ---------------------------------------------------------------------------
DAPR_CHART     ?= dapr --repo https://dapr.github.io/helm-charts --version $(DAPR_VERSION)
STRIMZI_CHART  ?= oci://quay.io/strimzi-helm/strimzi-kafka-operator --version $(STRIMZI_VERSION)
CNPG_CHART     ?= oci://ghcr.io/cloudnative-pg/charts/cloudnative-pg --version $(CNPG_VERSION)
ENVOY_GW_CHART ?= oci://docker.io/envoyproxy/gateway-helm --version $(ENVOY_GW_VERSION)
KEYCLOAK_RESOURCES ?= https://raw.githubusercontent.com/keycloak/keycloak-k8s-resources/$(KEYCLOAK_VERSION)/kubernetes
KEDA_CHART          ?= keda --repo https://kedacore.github.io/charts --version $(KEDA_VERSION)
ARGO_ROLLOUTS_CHART ?= argo-rollouts --repo https://argoproj.github.io/argo-helm --version $(ARGO_ROLLOUTS_VERSION)
PROM_STACK_CHART    ?= oci://ghcr.io/prometheus-community/charts/kube-prometheus-stack --version $(PROM_STACK_VERSION)

# Operator sizing for a laptop or CI runner. Production sizes come from the
# GitOps tree, not from here.
STRIMZI_SET  ?= --set watchAnyNamespace=false --set resources.requests.cpu=50m --set resources.requests.memory=256Mi
CNPG_SET     ?= --set resources.requests.cpu=50m --set resources.requests.memory=128Mi
ENVOY_GW_SET ?= --set deployment.replicas=1
ARGO_ROLLOUTS_SET ?= --set controller.replicas=1
# No node or cluster-state exporters and no admission webhook in a k3d cluster.
PROM_STACK_SET ?= --set nodeExporter.enabled=false --set kubeStateMetrics.enabled=false --set prometheusOperator.admissionWebhooks.enabled=false

# ---------------------------------------------------------------------------
# Local cluster
# ---------------------------------------------------------------------------
CLUSTER        ?= dai
KUBE_CONTEXT   ?= k3d-$(CLUSTER)
NAMESPACE      ?= durable-ai
ENV_DIR        ?= deploy/envs/dev
# k3d-managed registry: pushed to from the host, pulled from by the nodes.
REGISTRY_NAME  ?= $(CLUSTER)-registry
REGISTRY_PORT  ?= 5111
K3D_EXTRA_ARGS ?=
HELM_TIMEOUT   ?= 10m

KUBECTL := kubectl --context $(KUBE_CONTEXT)
HELM    := helm --kube-context $(KUBE_CONTEXT)

# ---------------------------------------------------------------------------
# Images
# ---------------------------------------------------------------------------
GO_SERVICES := gateway ingest knowledge
# The web image is built once its Dockerfile exists.
IMAGES := $(GO_SERVICES) agent $(if $(wildcard build/web.Dockerfile),web)
# A service is deployed when it has values in deploy/apps.
APPS := $(patsubst deploy/apps/%.yaml,%,$(wildcard deploy/apps/*.yaml))

# The host pushes to IMAGE_PUSH_PREFIX<name>; pods pull IMAGE_PULL_PREFIX<name>.
# Both name the same registry: the host reaches it on localhost, the nodes by
# its container name.
IMAGE_PUSH_PREFIX ?= localhost:$(REGISTRY_PORT)/durable-ai-
IMAGE_PULL_PREFIX ?= k3d-$(REGISTRY_NAME):$(REGISTRY_PORT)/durable-ai-
# A fresh tag per invocation, so a redeploy always rolls the pods.
ifndef TAG
TAG := dev-$(shell date +%Y%m%d%H%M%S)
endif
export TAG
# Extra `docker build` arguments. Behind a TLS-inspecting proxy:
#   make images EXTRA_BUILD_ARGS="--secret id=extra_ca,src=/path/to/ca.pem"
EXTRA_BUILD_ARGS ?=
export DOCKER_BUILDKIT := 1

# ---------------------------------------------------------------------------
# Tools
# ---------------------------------------------------------------------------
PYTHON  ?= python3
VENV    ?= .venv
TF_DIR  ?= infra/terraform/civo
LOG_DIR ?= dist/logs
KUSTOMIZATIONS = $(sort $(dir $(shell find deploy -name kustomization.yaml)))
# Every environment that has chart values: deploy/envs/<env>/values.yaml.
ENV_DIRS = $(patsubst %/values.yaml,%,$(wildcard deploy/envs/*/values.yaml))
# Not plain `./...`: some npm packages ship Go files, which would make
# web/node_modules part of the module once `npm ci` has run.
GO_PACKAGES = $(shell go list ./... | grep -v /node_modules/)
GO_FILES = $(shell find . -name '*.go' -not -path './web/*' -not -path './.git/*' -not -path './$(VENV)/*')

##@ General

.PHONY: help
help: ## Show this help
	@awk 'BEGIN {FS = ":.*##"} \
		/^##@/ {printf "\n\033[1m%s\033[0m\n", substr($$0, 5)} \
		/^[a-zA-Z0-9_-]+:.*##/ {printf "  \033[36m%-20s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)

##@ Code

.PHONY: test
test: test-go test-python ## Run the Go and Python unit tests

.PHONY: test-go
test-go: ## Run the Go unit tests with the race detector
	go test -race $(GO_PACKAGES)

$(VENV)/.installed: services/agent/requirements.lock
	$(PYTHON) -m venv $(VENV)
	$(VENV)/bin/pip install --quiet --disable-pip-version-check -r services/agent/requirements.lock pytest==$(PYTEST_VERSION)
	touch $@

.PHONY: test-python
test-python: $(VENV)/.installed ## Run the agent's unit tests in a virtualenv built from requirements.lock
	cd services/agent && $(abspath $(VENV))/bin/python -m pytest -q

.PHONY: lint
lint: lint-go lint-manifests lint-terraform ## Run every linter

.PHONY: lint-go
lint-go: ## go vet, gofmt check and golangci-lint
	go vet $(GO_PACKAGES)
	go vet -tags e2e ./test/e2e/
	@unformatted="$$(gofmt -l $(GO_FILES))"; \
	if [[ -n "$$unformatted" ]]; then echo "gofmt needed (run 'make fmt'):"; echo "$$unformatted"; exit 1; fi
	golangci-lint run ./...

.PHONY: lint-manifests
lint-manifests: ## helm lint the chart per service and environment, build every kustomization, validate with kubeconform
	@for env in $(ENV_DIRS); do for app in $(APPS); do \
		values="-f deploy/apps/$$app.yaml -f $$env/values.yaml"; \
		if [[ -f $$env/values-$$app.yaml ]]; then values="$$values -f $$env/values-$$app.yaml"; fi; \
		echo "==> helm lint $$app ($$env)"; \
		helm lint --quiet --strict deploy/charts/app $$values --set image.tag=lint; \
	done; done
	@for dir in $(KUSTOMIZATIONS); do \
		echo "==> kustomize $$dir"; \
		kubectl kustomize "$$dir" >/dev/null; \
	done
	@if command -v kubeconform >/dev/null; then $(MAKE) --no-print-directory kubeconform; \
	elif [[ -n "$${CI:-}" ]]; then echo "kubeconform is required in CI"; exit 1; \
	else echo "kubeconform not installed: schema validation skipped (go install github.com/yannh/kubeconform/cmd/kubeconform@$(KUBECONFORM_VERSION))"; fi

.PHONY: kubeconform
kubeconform: ## Validate the rendered chart and kustomizations against the Kubernetes schemas (custom resources are skipped)
	@for env in $(ENV_DIRS); do for app in $(APPS); do \
		values="-f deploy/apps/$$app.yaml -f $$env/values.yaml"; \
		if [[ -f $$env/values-$$app.yaml ]]; then values="$$values -f $$env/values-$$app.yaml"; fi; \
		echo "==> kubeconform chart/$$app ($$env)"; \
		helm template "$$app" deploy/charts/app -n $(NAMESPACE) $$values --set image.tag=lint \
			| kubeconform -strict -ignore-missing-schemas -summary; \
	done; done
	@for dir in $(KUSTOMIZATIONS); do \
		echo "==> kubeconform $$dir"; \
		kubectl kustomize "$$dir" | kubeconform -strict -ignore-missing-schemas -summary; \
	done

.PHONY: lint-terraform
lint-terraform: ## terraform fmt check (skipped locally when terraform is not installed)
	@if command -v terraform >/dev/null; then terraform fmt -check -recursive -diff $(TF_DIR); \
	elif [[ -n "$${CI:-}" ]]; then echo "terraform is required in CI"; exit 1; \
	else echo "terraform not installed: fmt check skipped"; fi

.PHONY: tools
tools: ## Install the pinned tools that `go install` provides (kubeconform) into GOBIN
	go install github.com/yannh/kubeconform/cmd/kubeconform@$(KUBECONFORM_VERSION)

.PHONY: fmt
fmt: ## Format Go and Terraform sources
	gofmt -w $(GO_FILES)
	@if command -v terraform >/dev/null; then terraform fmt -recursive $(TF_DIR); fi

##@ Images

.PHONY: images
images: $(addprefix image-,$(IMAGES)) ## Build every image locally with the real Dockerfiles (EXTRA_BUILD_ARGS, TAG)

.PHONY: $(addprefix image-,$(GO_SERVICES))
$(addprefix image-,$(GO_SERVICES)): image-%:
	docker build $(EXTRA_BUILD_ARGS) --build-arg SERVICE=$* --build-arg VERSION=$(TAG) \
		-f build/go.Dockerfile -t $(IMAGE_PUSH_PREFIX)$*:$(TAG) .

.PHONY: image-agent
image-agent:
	docker build $(EXTRA_BUILD_ARGS) -f build/agent.Dockerfile -t $(IMAGE_PUSH_PREFIX)agent:$(TAG) .

.PHONY: image-web
image-web:
	docker build $(EXTRA_BUILD_ARGS) -f build/web.Dockerfile -t $(IMAGE_PUSH_PREFIX)web:$(TAG) .

.PHONY: push
push: images ## Push the images to the local registry
	@for image in $(IMAGES); do docker push --quiet $(IMAGE_PUSH_PREFIX)$$image:$(TAG); done

##@ Local platform

.PHONY: up
up: cluster-up platform-up deploy ## Create the cluster, install the platform and deploy the services

.PHONY: cluster-up
cluster-up: ## Create the k3d cluster and its registry (no-op when they exist)
	@if k3d cluster list $(CLUSTER) >/dev/null 2>&1; then \
		echo "cluster $(CLUSTER) exists"; \
		if ! k3d registry list k3d-$(REGISTRY_NAME) >/dev/null 2>&1; then \
			echo "note: registry k3d-$(REGISTRY_NAME) does not exist, so this cluster was not created by 'make cluster-up'."; \
			echo "      Point IMAGE_PUSH_PREFIX and IMAGE_PULL_PREFIX at a registry its nodes can pull from."; \
		fi; \
	else \
		k3d registry list k3d-$(REGISTRY_NAME) >/dev/null 2>&1 \
			|| k3d registry create $(REGISTRY_NAME) --port 127.0.0.1:$(REGISTRY_PORT); \
		k3d cluster create $(CLUSTER) --image $(K3S_IMAGE) --servers 1 --agents 2 \
			--k3s-arg "--disable=traefik@server:0" \
			--port "8080:80@loadbalancer" --port "8443:443@loadbalancer" \
			--registry-use k3d-$(REGISTRY_NAME):$(REGISTRY_PORT) \
			--wait --timeout 300s $(K3D_EXTRA_ARGS); \
	fi
	k3d kubeconfig merge $(CLUSTER) --kubeconfig-merge-default >/dev/null
	$(KUBECTL) wait node --all --for=condition=Ready --timeout=180s

.PHONY: platform-up
platform-up: platform-operators platform-resources ## Install operators, then the dev dependencies and platform resources

.PHONY: platform-operators
platform-operators: ## Dapr, Strimzi, CloudNativePG, Keycloak operator, Envoy Gateway, Prometheus, KEDA, Argo Rollouts
	$(HELM) upgrade --install dapr $(DAPR_CHART) -n dapr-system --create-namespace \
		-f deploy/platform/dapr/values.yaml -f deploy/platform/dapr/values-dev.yaml \
		--wait --timeout $(HELM_TIMEOUT)
	$(HELM) upgrade --install strimzi $(STRIMZI_CHART) -n kafka --create-namespace \
		$(STRIMZI_SET) --wait --timeout $(HELM_TIMEOUT)
	$(HELM) upgrade --install cnpg $(CNPG_CHART) -n cnpg-system --create-namespace \
		$(CNPG_SET) --wait --timeout $(HELM_TIMEOUT)
	$(KUBECTL) create namespace auth --dry-run=client -o yaml | $(KUBECTL) apply -f -
	@for crd in keycloaks keycloakrealmimports keycloakoidcclients keycloaksamlclients; do \
		$(KUBECTL) apply --server-side --force-conflicts -f $(KEYCLOAK_RESOURCES)/$$crd.k8s.keycloak.org-v1.yml; \
	done
	$(KUBECTL) wait --for=condition=Established --timeout=60s \
		crd/keycloaks.k8s.keycloak.org crd/keycloakrealmimports.k8s.keycloak.org \
		crd/keycloakoidcclients.k8s.keycloak.org crd/keycloaksamlclients.k8s.keycloak.org
	@# The upstream manifest binds its ClusterRole to a ServiceAccount in the
	@# "keycloak" namespace; the operator runs in "auth" here.
	curl -fsSL $(KEYCLOAK_RESOURCES)/kubernetes.yml \
		| sed 's/^\(  *namespace:\) keycloak$$/\1 auth/' \
		| $(KUBECTL) apply -n auth -f -
	$(KUBECTL) -n auth rollout status deployment/keycloak-operator --timeout=300s
	$(HELM) upgrade --install eg $(ENVOY_GW_CHART) -n envoy-gateway-system --create-namespace \
		-f deploy/edge/values-envoy-gateway.yaml $(ENVOY_GW_SET) --wait --timeout $(HELM_TIMEOUT)
	@# Prometheus first: it brings the PodMonitor and PrometheusRule CRDs.
	$(HELM) upgrade --install monitoring $(PROM_STACK_CHART) -n observability --create-namespace \
		-f deploy/platform/observability/values-kube-prometheus-stack.yaml \
		-f deploy/platform/observability/values-kube-prometheus-stack-dev.yaml \
		$(PROM_STACK_SET) --wait --timeout $(HELM_TIMEOUT)
	$(HELM) upgrade --install keda $(KEDA_CHART) -n keda --create-namespace \
		-f deploy/platform/keda/values.yaml --wait --timeout $(HELM_TIMEOUT)
	$(HELM) upgrade --install argo-rollouts $(ARGO_ROLLOUTS_CHART) -n argo-rollouts --create-namespace \
		-f deploy/platform/argo-rollouts/values.yaml $(ARGO_ROLLOUTS_SET) --wait --timeout $(HELM_TIMEOUT)

.PHONY: platform-resources
platform-resources: ## MongoDB, object store, Kafka, Keycloak, Dapr components, edge gateway, tracing (waits for readiness)
	$(KUBECTL) apply -k deploy/platform/observability/manifests
	$(KUBECTL) apply -k deploy/dev-deps
	$(KUBECTL) apply -k deploy/kafka/dev
	$(KUBECTL) apply -k deploy/auth/dev
	@# $(ENV_DIR) creates the application namespace, which deploy/edge/dev also
	@# puts routes and policies into: it has to come first.
	$(KUBECTL) apply -k $(ENV_DIR)
	$(KUBECTL) apply -k deploy/edge/dev
	$(KUBECTL) -n observability rollout status deployment/otel-collector --timeout=300s
	$(KUBECTL) -n observability rollout status statefulset/tempo --timeout=300s
	$(KUBECTL) -n data rollout status statefulset/mongodb --timeout=300s
	$(KUBECTL) -n data rollout status deployment/objectstore --timeout=300s
	$(KUBECTL) -n data wait job/objectstore-bucket --for=condition=Complete --timeout=300s
	$(KUBECTL) -n kafka wait kafka/events --for=condition=Ready --timeout=600s
	$(KUBECTL) -n kafka wait kafkatopic --all --for=condition=Ready --timeout=300s
	$(KUBECTL) -n auth wait clusters.postgresql.cnpg.io/keycloak-db --for=condition=Ready --timeout=600s
	$(KUBECTL) -n auth wait keycloaks.k8s.keycloak.org/keycloak --for=condition=Ready --timeout=900s
	$(KUBECTL) -n auth wait keycloakrealmimports.k8s.keycloak.org/durable-ai --for=condition=Done --timeout=600s
	$(KUBECTL) -n edge rollout status deployment/valkey --timeout=300s
	$(KUBECTL) -n edge wait gateways.gateway.networking.k8s.io/edge --for=condition=Programmed --timeout=300s

.PHONY: deploy
deploy: push $(addprefix deploy-,$(APPS)) ## Build and push the images, then helm upgrade --install every service
	@# helm --wait covers Deployments but knows nothing about Argo Rollouts.
	@if [[ -n "$$($(KUBECTL) -n $(NAMESPACE) get rollouts.argoproj.io -o name 2>/dev/null)" ]]; then \
		$(KUBECTL) -n $(NAMESPACE) wait rollouts.argoproj.io --all --for=jsonpath='{.status.phase}'=Healthy --timeout=600s; \
	fi
	@echo "deployed $(APPS) with tag $(TAG): http://localhost:8080"

.PHONY: $(addprefix deploy-,$(APPS))
$(addprefix deploy-,$(APPS)): deploy-%: push
	$(HELM) upgrade --install $* deploy/charts/app -n $(NAMESPACE) \
		-f deploy/apps/$*.yaml -f $(ENV_DIR)/values.yaml $(addprefix -f ,$(wildcard $(ENV_DIR)/values-$*.yaml)) \
		--set image.repository=$(IMAGE_PULL_PREFIX)$* --set image.tag=$(TAG) \
		--wait --timeout $(HELM_TIMEOUT)

.PHONY: down
down: ## Delete the cluster and its registry
	@if k3d cluster list $(CLUSTER) >/dev/null 2>&1; then k3d cluster delete $(CLUSTER); fi
	@if k3d registry list k3d-$(REGISTRY_NAME) >/dev/null 2>&1; then k3d registry delete k3d-$(REGISTRY_NAME); fi

##@ Verification (against the local cluster)

.PHONY: require-context
require-context:
	@current="$$(kubectl config current-context 2>/dev/null || true)"; \
	if [[ "$$current" != "$(KUBE_CONTEXT)" ]]; then \
		echo "current kube context is '$$current', expected '$(KUBE_CONTEXT)'."; \
		echo "run: kubectl config use-context $(KUBE_CONTEXT)"; exit 1; \
	fi

.PHONY: e2e
e2e: ## End-to-end tests through the public API (E2E_BASE_URL, default http://localhost:8080)
	go test -tags e2e -count=1 ./test/e2e/

.PHONY: policy
policy: require-context ## Negative tests for access policies, tokens and network policies
	./test/policy/policy.sh

.PHONY: ratelimit
ratelimit: ## Per-tenant rate limit at the edge (throttles one dev tenant for a minute)
	./test/policy/ratelimit.sh

.PHONY: web-smoke
web-smoke: ## Browser smoke test of the deployed UI with Playwright (BASE_URL, default http://localhost:8080)
	cd web && BASE_URL=$${BASE_URL:-http://localhost:8080} node e2e/smoke.mjs

.PHONY: chaos
chaos: require-context ## Failure drills: kill workflow hosts, activity hosts, a Scheduler replica, and hosts during a durable timer
	./test/chaos/chaos.sh

.PHONY: load
load: require-context ## k6 load test: mixed reads, research runs and ingestion (creates one load user per tenant first)
	./test/load/setup-users.sh
	docker run --rm --network host -v $(CURDIR)/test/load:/scripts:ro grafana/k6:latest run \
		-e BASE_URL=$${BASE_URL:-http://localhost:8080} /scripts/load.js

.PHONY: status
status: ## Helm releases, platform resources and pods
	$(HELM) list -A
	-$(KUBECTL) get kafka,kafkatopic -n kafka
	-$(KUBECTL) get clusters.postgresql.cnpg.io,keycloaks.k8s.keycloak.org,keycloakrealmimports.k8s.keycloak.org -n auth
	-$(KUBECTL) get gateways.gateway.networking.k8s.io,httproutes.gateway.networking.k8s.io -A
	$(KUBECTL) get pods -A -o wide

.PHONY: logs
logs: ## Collect pod logs, descriptions and events into LOG_DIR (default dist/logs)
	@mkdir -p $(LOG_DIR)
	@$(KUBECTL) get pods -A -o wide > $(LOG_DIR)/pods.txt 2>&1 || true
	@$(KUBECTL) get events -A --sort-by=.lastTimestamp > $(LOG_DIR)/events.txt 2>&1 || true
	@$(HELM) list -A > $(LOG_DIR)/helm.txt 2>&1 || true
	@for ns in $$($(KUBECTL) get namespaces -o jsonpath='{.items[*].metadata.name}'); do \
		mkdir -p $(LOG_DIR)/$$ns; \
		$(KUBECTL) -n $$ns describe pods > $(LOG_DIR)/$$ns/describe-pods.txt 2>&1 || true; \
		for pod in $$($(KUBECTL) -n $$ns get pods -o jsonpath='{.items[*].metadata.name}'); do \
			$(KUBECTL) -n $$ns logs $$pod --all-containers --prefix --tail=2000 > $(LOG_DIR)/$$ns/$$pod.log 2>&1 || true; \
			if previous="$$($(KUBECTL) -n $$ns logs $$pod --all-containers --prefix --tail=2000 --previous 2>/dev/null)" && [[ -n "$$previous" ]]; then \
				printf '%s\n' "$$previous" > $(LOG_DIR)/$$ns/$$pod.previous.log; \
			fi; \
		done; \
	done
	@echo "logs written to $(LOG_DIR)"
