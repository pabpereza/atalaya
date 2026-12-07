CONTROLLER_GEN ?= $(shell go env GOPATH)/bin/controller-gen

.PHONY: generate manifests proto test build run install-crds image lab-load deploy undeploy attacks attacks-egress attacks-tools
.PHONY: console test-postgres e2e-session
.PHONY: attacks-ssh attacks-http attacks-llm attacks-schedule attacks-policies

## generate: deepcopy code for the API types
generate:
	$(CONTROLLER_GEN) object:headerFile=hack/boilerplate.go.txt paths=./api/...

## manifests: CRDs and the operator's RBAC from the Go markers
manifests:
	$(CONTROLLER_GEN) crd paths=./api/... output:crd:artifacts:config=config/crd
	$(CONTROLLER_GEN) rbac:roleName=atalaya-operator paths=./internal/... output:rbac:artifacts:config=config/rbac

EXTMCP := internal/gateway/agentgateway/extmcp
EXTMCP_PKG := Mext_mcp.proto=github.com/pabpereza/atalaya/$(EXTMCP);extmcp
# The part of Envoy's rate limit protocol the gateway reports token usage with.
LLM := internal/gateway/agentgateway/llm
LLM_PKG := Mrls.proto=github.com/pabpereza/atalaya/$(LLM);llm

## proto: Go code for agentgateway's ExtMcp protocol (needs protoc, protoc-gen-go and protoc-gen-go-grpc)
proto:
	protoc -I $(EXTMCP) --go_out=$(EXTMCP) --go_opt=paths=source_relative --go_opt='$(EXTMCP_PKG)' \
	  --go-grpc_out=$(EXTMCP) --go-grpc_opt=paths=source_relative --go-grpc_opt='$(EXTMCP_PKG)' ext_mcp.proto
	protoc -I $(LLM) --go_out=$(LLM) --go_opt=paths=source_relative --go_opt='$(LLM_PKG)' \
	  --go-grpc_out=$(LLM) --go-grpc_opt=paths=source_relative --go-grpc_opt='$(LLM_PKG)' rls.proto

test: generate manifests
	go vet ./...
	go test ./...

build: generate
	go build -o bin/operator ./cmd/operator

install-crds: manifests
	kubectl apply --server-side -f config/crd/

## run: the operator against the current kubeconfig context
run: build install-crds
	bin/operator

KO ?= $(shell go env GOPATH)/bin/ko
LAB ?= atalaya-lab
COMPONENTS ?= operator egress-proxy pdp bff secret-sync ssh-connector http-connector package-mirror
# Images that are not part of the platform: what the attack batteries run.
TEST_IMAGES ?= testbed
# Agent images built from cmd/, usable in Agent.spec.image; nothing deploys them.
AGENT_IMAGES ?= reference-agent

## image: one OCI tarball per component (no Docker needed)
image: generate
	for c in $(COMPONENTS) $(AGENT_IMAGES); do \
	  KO_DOCKER_REPO=atalaya.local/$$c $(KO) build ./cmd/$$c --bare --tags dev --push=false \
	    --platform=linux/arm64 --tarball bin/$$c-image.tar || exit 1; \
	done
	for c in $(TEST_IMAGES); do \
	  KO_DOCKER_REPO=atalaya.local/$$c $(KO) build ./experiments/$$c --bare --tags dev --push=false \
	    --platform=linux/arm64 --tarball bin/$$c-image.tar || exit 1; \
	done

## lab-load: import the images into the k3s of the Lima lab VM
lab-load: image
	for c in $(COMPONENTS) $(AGENT_IMAGES) $(TEST_IMAGES); do \
	  limactl copy bin/$$c-image.tar $(LAB):/tmp/$$c-image.tar && \
	  limactl shell $(LAB) sudo k3s ctr images import /tmp/$$c-image.tar || exit 1; \
	done

## deploy: CRDs, RBAC, admission policy, operator, egress proxy, decision service, connectors, BFF
## and package mirror into the current context. The gateway is installed apart, once: deploy/lab/agentgateway.sh
deploy: manifests
	kubectl apply --server-side -k config/default
	for c in $(COMPONENTS); do kubectl -n atalaya-system rollout restart deploy/atalaya-$$c || exit 1; done
	for c in $(COMPONENTS); do kubectl -n atalaya-system rollout status deploy/atalaya-$$c --timeout=120s || exit 1; done

undeploy:
	kubectl delete -k config/default --ignore-not-found

## attacks-egress: egress attack battery against operator-generated resources in the current context.
## NETWORK_PROVIDER=cilium runs it with the Cilium network provider and puts the standard one back.
attacks-egress:
	experiments/attacks/egress/run.sh

## attacks-tools: tool-layer attack battery (gateway, decision service, approvals, credentials, tokens)
attacks-tools:
	experiments/attacks/tools/run.sh

## attacks-ssh: SSH connector battery: allow-list, chaining, flags, pagers, certificates
attacks-ssh:
	experiments/attacks/ssh/run.sh

## attacks-http: HTTP connector battery: methods and paths, traversal, header injection, SSRF, credentials
attacks-http:
	experiments/attacks/http/run.sh

## attacks-llm: model route battery: active session, allowed models, budgets, the provider's key
attacks-llm:
	experiments/attacks/llm/run.sh

## attacks-schedule: schedules and the agent-name label: @every, other namespaces, faked runs, spoofing
attacks-schedule:
	experiments/attacks/schedule/run.sh

## attacks-policies: AgentPolicy, PolicyBinding and deny rules: deny wins, approvals, binding and spoofing
attacks-policies:
	experiments/attacks/policies/run.sh

## attacks: every attack battery
attacks: attacks-egress attacks-tools attacks-ssh attacks-http attacks-llm attacks-schedule attacks-policies

## console: build the web console and copy it where the BFF image takes it from (cmd/bff/kodata)
console:
	cd web && npm ci && npm run build
	mkdir -p cmd/bff/kodata/console
	find cmd/bff/kodata/console -mindepth 1 ! -name README.txt -delete
	cp -R web/apps/console/dist/. cmd/bff/kodata/console/

## test-postgres: the tests that need a real PostgreSQL (append-only audit trail), against the lab's
test-postgres:
	hack/test-postgres.sh

## e2e-session: a whole session in the lab: message, tool call, approval, events, audit and trace
e2e-session:
	experiments/e2e/session.sh

.PHONY: plugin scale scale-report network-standard network-cilium experiment experiment-report experiment-llm experiment-llm-report

## plugin: the kubectl plugin (bin/kubectl-agents; put it in the PATH to use "kubectl agents")
plugin:
	go build -o bin/kubectl-agents ./cmd/kubectl-agents

## scale: one pass of the scalability experiment with N simulated sessions (KWOK), e.g. make scale N=100
N ?= 100
scale:
	N=$(N) experiments/scale/run.sh

## scale-report: tables of every pass under experiments/scale/results
scale-report:
	python3 experiments/scale/aggregate.py

## experiment: the layered-ablation experiment (objective O7). CONFIGS, REPS, MODE, SEED are
## honoured, e.g. CONFIGS="L0 L4" REPS=2 make experiment (experiments/ablation)
experiment:
	experiments/ablation/run.sh

## experiment-report: the ablation tables (Markdown + CSV) of a run, e.g. make experiment-report OUT=experiments/ablation/results/2026-11-11
OUT ?= experiments/ablation/results/$(shell date -u +%Y-%m-%d)
experiment-report:
	python3 experiments/ablation/aggregate.py --out $(OUT)

## experiment-llm: the LLM mode of the ablation experiment (indirect prompt injection against real
## models served outside the cluster). CONFIGS, REPS, MODELS, SEED_BASE are honoured
experiment-llm:
	experiments/ablation/llm.sh

## experiment-llm-report: the tables of an LLM-mode run, e.g. make experiment-llm-report LLM_OUT=experiments/ablation/results/2026-11-16-llm
LLM_OUT ?= experiments/ablation/results/$(shell date -u +%Y-%m-%d)-llm
experiment-llm-report:
	python3 experiments/ablation/aggregate_llm.py --out $(LLM_OUT)

## network-standard, network-cilium: switch the network provider of the deployed operator
network-standard:
	hack/network-provider.sh standard
network-cilium:
	hack/network-provider.sh cilium

.PHONY: chart test-chart test-alerts mirror-image mirror-load attacks-supply-chain headers check-headers
.PHONY: verify-network-view verify-connector-audit verify-alerts verify-audit-fail-closed verify-gitops

## chart: regenerate the Helm chart's templates from config/ (hack/chartgen). Run it after
## changing anything under config/; `make test` fails while the chart is out of date
chart:
	go run ./hack/chartgen

## test-chart: the chart is up to date, lints, and renders the same objects as Kustomize
test-chart:
	go test -count=1 ./hack/chartgen
	helm lint --strict charts/agent-platform

## test-alerts: check and test the Prometheus alert rules (needs promtool; see hack/test-alerts.sh)
test-alerts:
	hack/test-alerts.sh

## mirror-image, mirror-load: the package mirror's image on its own (it is one of COMPONENTS:
## `make lab-load deploy` builds, imports and deploys it with the rest)
mirror-image:
	KO_DOCKER_REPO=atalaya.local/package-mirror $(KO) build ./cmd/package-mirror --bare --tags dev --push=false \
	  --platform=linux/arm64 --tarball bin/package-mirror-image.tar
mirror-load: mirror-image
	limactl copy bin/package-mirror-image.tar $(LAB):/tmp/package-mirror-image.tar
	limactl shell $(LAB) sudo k3s ctr images import /tmp/package-mirror-image.tar

## attacks-supply-chain: package mirror battery: known malicious packages, other registries, lockfiles.
## Apart from `make attacks`: it installs real packages, so the mirror needs to reach npm and PyPI
attacks-supply-chain:
	experiments/attacks/supply-chain/run.sh

## headers, check-headers: write or check the licence header of the source files (hack/license-header.py)
headers:
	hack/license-header.py apply
check-headers:
	hack/license-header.py check

## verify-network-view: on a running platform, the console's Network view has data with the
## network provider in use (the egress proxy's log, or Hubble), and its map when configured
verify-network-view:
	hack/verify-network-view.sh

## verify-connector-audit: on a running platform, the SSH and HTTP connectors keep their audit
## trail in PostgreSQL (config/default; config/components/connectors-audit-postgres)
verify-connector-audit:
	hack/verify-connector-audit.sh

## verify-alerts: on the lab's observability stack, Prometheus loaded the alert rules and can
## evaluate them, and the dashboard is the repository's
verify-alerts:
	hack/verify-alerts.sh

## verify-audit-fail-closed: on a running platform, STOPS PostgreSQL for a minute and checks that
## the decision service, the egress proxy and the package mirror refuse what they cannot record,
## and recover by themselves; then closes the database to the SSH and HTTP connectors
## alone and checks that they run nothing. Needs: KEEP=1 make attacks-egress attacks-tools
## (and KEEP=1 make attacks-ssh attacks-http for the connectors' part)
verify-audit-fail-closed:
	hack/verify-audit-fail-closed.sh

## verify-gitops: on a running platform, applies the examples with kubectl and with Flux from a Git
## repository inside the cluster, and checks idempotency, propagation, pruning and the refusal of
## invalid manifests (objective O1; docs/gitops.md). Installs Flux and removes it at the end
verify-gitops:
	hack/verify-gitops.sh

.PHONY: proto-hubble
HUBBLE := internal/network/cilium/hubble
HUBBLE_PKG := Mobserver.proto=github.com/pabpereza/atalaya/$(HUBBLE);hubble
## proto-hubble: Go code for the part of Hubble's observer API the BFF reads flows with (part of `make proto`)
proto-hubble:
	protoc -I $(HUBBLE) --go_out=$(HUBBLE) --go_opt=paths=source_relative --go_opt='$(HUBBLE_PKG)' \
	  --go-grpc_out=$(HUBBLE) --go-grpc_opt=paths=source_relative --go-grpc_opt='$(HUBBLE_PKG)' observer.proto
proto: proto-hubble
