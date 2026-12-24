# kube-apiserver for the envtest suites. Before a release, also run 1.35.x,
# the oldest supported version, and 1.37.x (see CONTRIBUTING.md).
ENVTEST_K8S_VERSION ?= 1.36.x
# How long make fuzz runs each fuzz target.
FUZZTIME ?= 30s

# The version make *-image stamps into the binaries, and make bundle into the
# image tags; GoReleaser passes its own.
VERSION ?= $(shell git describe --tags --always --dirty)
GORELEASER_VERSION ?= v2.20.6

GATEWAY_IMAGE ?= qumine/gateway:dev
IMAGE_ARCH ?= $(shell docker version --format '{{.Server.Arch}}')
GATEWAY ?= qumine-system/minecraft

CHART := charts/gateway
GENERATED := $(CHART)/crds $(CHART)/files ':(glob)api/gateway/**/zz_generated.*.go' config/rbac/role.yaml
.PHONY: all generate manifests vet lint test test-compat verify gateway-build gateway-image gateway-run gateway-deploy bundle goreleaser release-snapshot
all: generate manifests vet test
generate:
	go tool controller-gen object:headerFile=api/hack/boilerplate.go.txt paths=./api/gateway/...
manifests:
	go tool controller-gen crd paths=./api/gateway/... output:crd:artifacts:config=$(CHART)/crds
	go tool controller-gen rbac:roleName=qumine-gateway paths=. output:rbac:artifacts:config=config/rbac
	mkdir -p $(CHART)/files
	cp config/rbac/*.yaml $(CHART)/files/
vet:
	go vet ./...

# The package walk skips hack/voice and files behind build tags.
lint:
	@files=$$(git ls-files -z '*.go' | xargs -0 gofmt -l) || exit 1; \
	if [ -n "$$files" ]; then printf 'Run gofmt on these files:\n%s\n' "$$files"; exit 1; fi
	golangci-lint run --build-tags=holdreports ./...

# The full suite runs once. Only the root package starts a Kubernetes API
# server, so only it needs to repeat on the other supported versions.
TEST_PACKAGES := ./...
test-compat: TEST_PACKAGES := .
.PHONY: test-1.35 test-1.37
test-1.35 test-1.37:
	$(MAKE) test-compat ENVTEST_K8S_VERSION=$(@:test-%=%).x

# Without assets the envtest suites skip, so finding them must succeed first.
test test-compat:
	assets="$$(go tool setup-envtest use $(ENVTEST_K8S_VERSION) -p path)" && test -n "$$assets" && \
		KUBEBUILDER_ASSETS="$$assets" go test -race -count=1 $(TEST_PACKAGES)

verify: generate manifests ## Fail when generated files differ from the committed ones.
	git diff --exit-code -- $(GENERATED)
	@untracked="$$(git ls-files --others --exclude-standard -- $(GENERATED))"; \
		if [ -n "$$untracked" ]; then echo "untracked generated files:"; echo "$$untracked"; exit 1; fi

.PHONY: fuzz
fuzz:
	go test -run='^$$' -fuzz='^FuzzParse$$' -fuzztime=$(FUZZTIME) ./minecraft
	@set -e; for target in FuzzRewriteOffer FuzzRewriteAnswer FuzzBindingUsername; do \
		go test -run='^$$' -fuzz="^$$target"'$$' -fuzztime=$(FUZZTIME) ./nethernet; \
	done
gateway-build:
	go build -o bin/gateway ./cmd/gateway

.PHONY: gateway-binary
gateway-binary:
	arch="$(IMAGE_ARCH)"; test -n "$$arch" || { echo "set IMAGE_ARCH: the Docker daemon's architecture is unknown" >&2; exit 1; }; \
	CGO_ENABLED=0 GOOS=linux GOARCH=$$arch go build -trimpath -ldflags="-s -w -X main.version=$(VERSION)" -o bin/linux/$$arch/gateway ./cmd/gateway

gateway-image: gateway-binary
	docker build -f Dockerfile --platform linux/$(IMAGE_ARCH) -t $(GATEWAY_IMAGE) bin

gateway-run: ## Against the current kubeconfig context, as a single replica.
	go run ./cmd/gateway --gateway=$(GATEWAY) --leader-elect=false --lease-namespace=qumine-system

gateway-deploy:
	kubectl apply --server-side -f $(CHART)/crds/
	kubectl apply --server-side -k config

bundle:
	mkdir -p bin/release
	cat $(CHART)/crds/*.yaml > bin/release/qumine-crds.yaml
	printf '%s\n' 'resources: [../../config]' 'images:' \
		'- {name: qumine/gateway, newName: ghcr.io/qumine/gateway, newTag: "$(VERSION:v%=%)"}' > bin/release/kustomization.yaml
	kubectl kustomize bin/release > bin/release/workload.yaml
	{ cat bin/release/qumine-crds.yaml; echo ---; cat bin/release/workload.yaml; } > bin/release/qumine-install.yaml

goreleaser: ## GoReleaser $(GORELEASER_VERSION) in bin/.
	GOBIN=$(CURDIR)/bin go install github.com/goreleaser/goreleaser/v2@$(GORELEASER_VERSION)

# GoReleaser leaves a release's extra files where they are, so the bundle and
# chart are copied beside the snapshot's checksums.txt.
release-snapshot: goreleaser chart ## What a release builds, into dist/. Nothing is pushed or published.
	bin/goreleaser check
	bin/goreleaser release --snapshot --clean
	$(MAKE) verify-snapshot

.PHONY: verify-release-files verify-snapshot
verify-release-files:
	@set -eu; version=$$(awk '/^version:/ {print $$2}' $(CHART)/Chart.yaml); \
		for file in bin/release/qumine-crds.yaml bin/release/qumine-install.yaml "bin/qumine-gateway-$$version.tgz"; do \
			awk '{print $$2}' dist/checksums.txt | grep -Fx "$${file##*/}" >/dev/null; \
			cp "$$file" dist/; \
		done
	@set -eu; version=$$(jq -er .version dist/metadata.json); \
		for os in linux darwin windows; do \
			ext=tar.gz; if [ "$$os" = windows ]; then ext=zip; fi; \
			for arch in amd64 arm64; do \
				file="qumine-gateway_$${version}_$${os}_$$arch.$$ext"; \
				awk '{print $$2}' dist/checksums.txt | grep -Fx "$$file" >/dev/null; \
			done; \
		done
	cd dist && shasum -a 256 -c checksums.txt

verify-snapshot: verify-release-files
	@set -eu; version=$$(jq -er .version dist/metadata.json); \
		cli=bin/qumine-gateway; \
		tar -xzf "dist/qumine-gateway_$${version}_$$(go env GOOS)_$$(go env GOARCH).tar.gz" -C bin qumine-gateway; \
		test "$$("$$cli" --version)" = "$$version"; \
		"$$cli" explain --help; \
		native=$$(docker version --format '{{.Server.Arch}}'); \
		for arch in amd64 arm64; do \
			image="ghcr.io/qumine/gateway:$$version-$$arch"; \
			test "$$(docker image inspect --format '{{.Os}}/{{.Architecture}} {{.Config.User}}' "$$image")" = "linux/$$arch 65532:65532"; \
			if [ "$$arch" = "$$native" ]; then \
				actual=$$(docker run --rm --pull=never --network=none --read-only --cap-drop=ALL \
					--security-opt=no-new-privileges "$$image" --version); \
				test "$$actual" = "$$version"; \
			fi; \
		done

HELM ?= helm
# Offline Helm defaults to the Kubernetes version it was built with.
CHART_KUBE_VERSIONS := 1.35.0 1.36.0 1.37.0
BEDROCK_VALUES = --set replicaCount=1,bedrock.enabled=true --set 'bedrock.advertiseAddresses[0]=192.0.2.5'
TEMPLATE = $(HELM) template test $(CHART) --kube-version $(firstword $(CHART_KUBE_VERSIONS))
.PHONY: chart package-chart
chart:
	$(HELM) lint --strict $(CHART)
	@out=$$($(TEMPLATE) -f config/samples/shared-values.yaml --set voiceChat.enabled=true \
		--set replicaCount=1,bedrock.enabled=true --set 'bedrock.advertiseAddresses[0]=192.0.2.5' \
		--set 'extraArgs[0]=--shutdown-timeout=60s') && \
		test "$$(echo "$$out" | grep -c 'from: Selector')" = 3 && \
		echo "$$out" | grep -F 'terminationGracePeriodSeconds: 75' >/dev/null
	@out=$$($(TEMPLATE) --set preStopSeconds=35 --set 'extraArgs[0]=--shutdown-timeout=1s') && \
		echo "$$out" | grep -F 'terminationGracePeriodSeconds: 55' >/dev/null
	@if $(TEMPLATE) --set gateway.javaPort=8080 >/dev/null 2>&1; then echo 'public metrics port accepted'; exit 1; fi
	@out=$$($(TEMPLATE) --set gateway.javaPort=8080 --set 'extraArgs[0]=--metrics-bind-address=0') && \
		! echo "$$out" | grep -F 'name: metrics' >/dev/null
	@set -e; for kube in $(CHART_KUBE_VERSIONS); do \
		echo "Rendering $(CHART) for Kubernetes $$kube"; \
		$(HELM) template test $(CHART) --kube-version "$$kube" --include-crds >/dev/null; \
	done
	@if $(HELM) template test $(CHART) --kube-version 1.34.99 >/dev/null 2>&1; then \
		echo "chart accepted Kubernetes 1.34"; exit 1; \
	fi
	@out=$$($(TEMPLATE) $(BEDROCK_VALUES)) && \
		test "$$(echo "$$out" | grep -Ec '(containerPort|port): 19132$$')" = 5 && \
		test "$$(echo "$$out" | grep -Ec '(containerPort|port): 25565$$')" = 3 && \
		! echo "$$out" | grep -q -- '--bedrock-advertise-port'
	@out=$$($(TEMPLATE) $(BEDROCK_VALUES) --set gateway.javaEnabled=false,gateway.createClass=false,gateway.name=bedrock) && \
		test "$$(echo "$$out" | grep -Ec '(containerPort|port): 19132$$')" = 5 && \
		! echo "$$out" | grep -Eq '25565|name: java$$|kind: GatewayClass$$'
	@# Helm removes null keys, simulating reused values from before javaEnabled.
	@out=$$($(TEMPLATE) --set gateway.javaEnabled=null) && \
		test "$$(echo "$$out" | grep -Ec '(containerPort|port): 25565$$')" = 3
	@if $(TEMPLATE) --set-string gateway.javaEnabled=false >/dev/null 2>&1; then echo 'string javaEnabled accepted'; exit 1; fi
	@if $(TEMPLATE) --set gateway.javaEnabled=false >/dev/null 2>&1; then echo 'empty listener list accepted'; exit 1; fi
	@out=$$($(TEMPLATE) $(BEDROCK_VALUES) --set bedrock.port=19133,bedrock.advertisePort=30132) && \
		test "$$(echo "$$out" | grep -Ec '(containerPort|port): 19133$$')" = 5 && \
		echo "$$out" | grep -q -- '--bedrock-advertise-port=30132'
	@for bad in gateway.javaEnabled=false,voiceChat.enabled=true replicaCount=2 bedrock.port=1023 bedrock.port=65536 bedrock.port=25565 \
		bedrock.port=8080 bedrock.port=8081 bedrock.port=24454,voiceChat.enabled=true \
		bedrock.advertisePort=-1 bedrock.advertisePort=65536 bedrock.advertisePort=1.5; do \
		if $(TEMPLATE) $(BEDROCK_VALUES) --set "$$bad" >/dev/null 2>&1; then \
			echo "invalid Bedrock configuration accepted: $$bad"; exit 1; \
		fi; \
	done
	@if $(TEMPLATE) --set bedrock.enabled=true >/dev/null 2>&1; then echo 'invalid Bedrock configuration accepted'; exit 1; fi
	@version="$$(awk '/^appVersion:/ {gsub(/"/,"",$$2); print $$2}' $(CHART)/Chart.yaml)"; \
		out=$$($(TEMPLATE)) && \
		echo "$$out" | grep -F 'image: "ghcr.io/qumine/gateway:'"$$version"'"' >/dev/null
	@out=$$($(TEMPLATE) --set image.repository=local/test --set image.tag=dev --set 'imagePullSecrets[0].name=demo-pull') && \
		echo "$$out" | grep -F 'image: "local/test:dev"' >/dev/null && echo "$$out" | grep -F 'name: demo-pull' >/dev/null
	$(MAKE) package-chart

package-chart:
	mkdir -p bin
	$(HELM) package $(CHART) -d bin
