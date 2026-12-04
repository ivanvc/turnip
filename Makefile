.PHONY: build docker-build docker-push test docs-check test-load test-kind lint manifests-check workflows-check openspec-check spec-diff fmt proto-gen clean

BIN_DIR := bin
SERVER_BIN := $(BIN_DIR)/server
RUNNER_BIN := $(BIN_DIR)/runner

# IMAGE_REPO is the repository path the two images share: the Server is
# $(IMAGE_REPO)/server and the Runner is $(IMAGE_REPO)/runner. TAG is the
# full 40-character commit SHA of HEAD. Override per invocation, e.g.
# `make docker-build IMAGE_REPO=localhost/turnip TAG=dev`.
IMAGE_REPO ?= ghcr.io/turnip-sh/turnip
TAG ?= $(shell git rev-parse HEAD)

build: $(SERVER_BIN) $(RUNNER_BIN)

$(SERVER_BIN):
	go build -o $(SERVER_BIN) ./cmd/server

$(RUNNER_BIN):
	go build -o $(RUNNER_BIN) ./cmd/runner

# docker-build builds both images for the local platform and loads them
# into the local Docker image store.
docker-build:
	docker buildx build --load -f build/server/Dockerfile -t $(IMAGE_REPO)/server:$(TAG) .
	docker buildx build --load -f build/runner/Dockerfile -t $(IMAGE_REPO)/runner:$(TAG) .

# docker-push builds both images for linux/amd64 and linux/arm64 and
# pushes them. Needs a buildx builder that supports multi-platform
# builds and a registry login. A published tag never moves, as CI holds
# it, so it refuses a working tree that differs from HEAD (whose SHA is
# the default tag) and a tag that already exists.
docker-push:
	@git diff --quiet HEAD -- || { echo "docker-push: the working tree differs from HEAD; commit or stash first, so the tag names the code it holds" >&2; exit 1; }
	@for image in server runner; do \
		if docker buildx imagetools inspect $(IMAGE_REPO)/$$image:$(TAG) >/dev/null 2>&1; then \
			echo "docker-push: $(IMAGE_REPO)/$$image:$(TAG) already exists; a published tag is never pushed again" >&2; exit 1; \
		fi; \
	done
	docker buildx build --platform linux/amd64,linux/arm64 --push -f build/server/Dockerfile -t $(IMAGE_REPO)/server:$(TAG) .
	docker buildx build --platform linux/amd64,linux/arm64 --push -f build/runner/Dockerfile -t $(IMAGE_REPO)/runner:$(TAG) .

# openspec-check validates every open change that has specs, then fails on
# a change whose tasks are all checked but which is not archived (a change
# is archived in the pull request that finishes it), on an open change
# missing from the roadmap, and on two open changes that touch one
# requirement unless one names the other in the roadmap's "Depends on"
# column. It then archives them all, in that order, on a scratch copy.
# Needs npx (for the OpenSpec CLI) and jq.
openspec-check:
	tools/openspec.sh check

# spec-diff archives the open changes in order on a scratch copy and
# prints, word by word, what each one did to the specs: against the main
# specs, or the open changes it builds on. CHANGE=<name> limits it to one
# change. CI writes it to the run's job summary.
spec-diff:
	tools/openspec.sh diff $(CHANGE)

test: docs-check
	go test -race ./...

# Tools that are not Go modules of their own are downloaded into
# $(BIN_DIR) on first use, as their release binaries, and verified against
# the release's published checksums. Each one's version is the image tag
# in build/tools/<tool>/Dockerfile, a file never built that exists only
# so Dependabot opens a pull request for each new release. The binary's
# name carries its version, so a bumped tag downloads the new one (and
# removes the old). Nothing is installed outside this repository.
UNAME_S := $(shell uname -s)
UNAME_M := $(shell uname -m)
ARCH_ARM := $(filter arm64 aarch64,$(UNAME_M))

# docs-check verifies every relative link and #anchor in the repository's
# Markdown resolves, with lychee (https://github.com/lycheeverse/lychee),
# offline: external links are not fetched. It reads only the files git
# tracks, so untracked scratch directories are never checked, and skips
# .kiro/ and openspec/ (specs cite paths as history, not as links to
# follow).
LYCHEE_VERSION := $(shell sed -n 's|^FROM docker.io/lycheeverse/lychee:||p' build/tools/lychee/Dockerfile)
LYCHEE := $(BIN_DIR)/lychee-$(LYCHEE_VERSION)
ifeq ($(UNAME_S),Darwin)
  LYCHEE_TARGET := $(if $(ARCH_ARM),aarch64,x86_64)-apple-darwin
else
  LYCHEE_TARGET := $(if $(ARCH_ARM),aarch64,x86_64)-unknown-linux-gnu
endif
LYCHEE_URL := https://github.com/lycheeverse/lychee/releases/download/lychee-v$(LYCHEE_VERSION)/lychee-$(LYCHEE_TARGET).tar.gz

$(LYCHEE):
	@mkdir -p $(BIN_DIR)
	@tmp=$$(mktemp -d); trap 'rm -rf "$$tmp"' EXIT; \
	curl -sSfL -o "$$tmp/lychee-$(LYCHEE_TARGET).tar.gz" "$(LYCHEE_URL)" && \
	curl -sSfL -o "$$tmp/sha256" "$(LYCHEE_URL).sha256" && \
	(cd "$$tmp" && $(SHA256_CHECK) sha256) && \
	tar -xzf "$$tmp/lychee-$(LYCHEE_TARGET).tar.gz" -C "$$tmp" && \
	rm -f $(BIN_DIR)/lychee-* && \
	mv "$$tmp/lychee-$(LYCHEE_TARGET)/lychee" $@ && \
	echo "downloaded lychee $(LYCHEE_VERSION) ($(LYCHEE_TARGET)) to $@"

docs-check: $(LYCHEE)
	$(LYCHEE) --offline --include-fragments --no-progress $$(git ls-files '*.md' ':!:.kiro/**' ':!:openspec/**')

# lint runs golangci-lint from its release binary, which its maintainers
# recommend over building it from source.
GOLANGCI_LINT_VERSION := $(shell sed -n 's|^FROM docker.io/golangci/golangci-lint:v||p' build/tools/golangci-lint/Dockerfile)
GOLANGCI_LINT := $(BIN_DIR)/golangci-lint-$(GOLANGCI_LINT_VERSION)
GOLANGCI_LINT_TARGET := $(if $(filter Darwin,$(UNAME_S)),darwin,linux)-$(if $(ARCH_ARM),arm64,amd64)
GOLANGCI_LINT_BASE := https://github.com/golangci/golangci-lint/releases/download/v$(GOLANGCI_LINT_VERSION)
GOLANGCI_LINT_ARCHIVE := golangci-lint-$(GOLANGCI_LINT_VERSION)-$(GOLANGCI_LINT_TARGET)

$(GOLANGCI_LINT):
	@mkdir -p $(BIN_DIR)
	@tmp=$$(mktemp -d); trap 'rm -rf "$$tmp"' EXIT; \
	curl -sSfL -o "$$tmp/$(GOLANGCI_LINT_ARCHIVE).tar.gz" "$(GOLANGCI_LINT_BASE)/$(GOLANGCI_LINT_ARCHIVE).tar.gz" && \
	curl -sSfL "$(GOLANGCI_LINT_BASE)/golangci-lint-$(GOLANGCI_LINT_VERSION)-checksums.txt" \
		| grep " $(GOLANGCI_LINT_ARCHIVE).tar.gz$$" > "$$tmp/sha256" && \
	(cd "$$tmp" && $(SHA256_CHECK) sha256) && \
	tar -xzf "$$tmp/$(GOLANGCI_LINT_ARCHIVE).tar.gz" -C "$$tmp" && \
	rm -f $(BIN_DIR)/golangci-lint-* && \
	mv "$$tmp/$(GOLANGCI_LINT_ARCHIVE)/golangci-lint" $@ && \
	echo "downloaded golangci-lint $(GOLANGCI_LINT_VERSION) ($(GOLANGCI_LINT_TARGET)) to $@"

# SHA256_CHECK verifies a sha256sum-format file: sha256sum on Linux,
# shasum on macOS.
SHA256_CHECK := $$(command -v sha256sum >/dev/null && echo "sha256sum -c --quiet" || echo "shasum -a 256 -c --quiet")

# test-load runs the ha-validation Load Test (Requirement 1.4): 100
# concurrent webhook events against a real Redis. Needs
# TURNIP_TEST_REDIS_ADDR set to a real Redis instance; not part of the
# default `test` target (Requirement 1.7).
test-load:
	go test -tags load -race ./internal/orchestrator/... -run TestLoad -timeout 60s

# test-kind stands up a real kind cluster, deploys deployment-kustomize's
# kind overlay (Requirement 1.5), and runs the RBAC/networking checks in
# test/load/kind_test.go against it — always tearing the cluster down
# afterward, success or failure. Needs kind, docker, and kubectl on PATH;
# not part of the default `test` target (Requirement 1.7).
#
# If kube-proxy/coredns fail with "too many open files" and the Deployment
# never goes Available, your host's fs.inotify.max_user_instances is too
# low (kind's own documented minimum is 512; many minimal Linux setups
# default to 128) — see https://kind.sigs.k8s.io/docs/user/known-issues/#pod-errors-due-to-too-many-open-files.
# Fix: `sudo sysctl fs.inotify.max_user_watches=524288 fs.inotify.max_user_instances=8192`.
KIND_CLUSTER := turnip-ha
test-kind:
	set -e; \
	trap 'kind delete cluster --name $(KIND_CLUSTER)' EXIT; \
	kind create cluster --name $(KIND_CLUSTER); \
	docker buildx build --load -f build/server/Dockerfile -t $(IMAGE_REPO)/server:dev .; \
	docker buildx build --load -f build/runner/Dockerfile -t $(IMAGE_REPO)/runner:dev .; \
	kind load docker-image $(IMAGE_REPO)/server:dev --name $(KIND_CLUSTER); \
	kind load docker-image $(IMAGE_REPO)/runner:dev --name $(KIND_CLUSTER); \
	kubectl create namespace turnip-system; \
	kubectl create namespace turnip-runners; \
	KEY=$$(mktemp); \
	openssl genrsa -out $$KEY 2048 2>/dev/null; \
	kubectl create secret generic turnip-server-secrets -n turnip-system \
		--from-literal=webhook-secret=test \
		--from-literal=redis-password=test \
		--from-file=private-key=$$KEY; \
	rm -f $$KEY; \
	kubectl apply -n turnip-system -f test/load/redis.yaml; \
	kubectl apply -k deploy/overlays/kind; \
	kubectl wait -n turnip-system --for=condition=available deployment/turnip-server --timeout=120s; \
	go test -tags kind -race ./test/load/... -timeout 360s

lint: $(GOLANGCI_LINT)
	$(GOLANGCI_LINT) run ./...

# manifests-check validates deploy/'s rendered kind overlay with
# kubeconform, run from tools/go.mod (a module of its own, so the tools
# never touch turnip's go.mod). Needs kubectl on PATH.
manifests-check:
	kubectl kustomize deploy/overlays/kind | go tool -modfile=tools/go.mod kubeconform -strict -summary

# workflows-check lints .github/workflows with actionlint, run from
# tools/go.mod like kubeconform. It runs shellcheck over each run: script
# when shellcheck is on PATH (CI's runners have it).
workflows-check:
	go tool -modfile=tools/go.mod actionlint

fmt:
	gofmt -w .

proto-gen:
	cd proto && buf generate

clean:
	rm -rf $(BIN_DIR)
