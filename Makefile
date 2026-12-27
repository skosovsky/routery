export GOWORK := off
export PATH := $(CURDIR)/.tools/go/bin:$(CURDIR)/.tools/bin:$(PATH)
.DEFAULT_GOAL := test
export GIT_ALLOW_PROTOCOL := https:file
MODULES := $(sort $(patsubst ./%,%,$(shell find . -type d \( -name '.*' ! -name '.' -o -name vendor -o -name testdata \) -prune -o -type f -name go.mod -exec dirname {} \;)))

.PHONY: test test-integration test-e2e test-live cover bench fuzz
.PHONY: lint fix modules
.PHONY: test-prompty-consumer
.PHONY: release-patch release release-inspect release-resume release-finish release-abandon release-check vuln

export RELEASE_SOURCE
CHECK := $(CURDIR)/scripts/check.py

test test-integration test-e2e test-live bench cover fuzz:
	@for module in $(MODULES); do \
		printf '\n[%s] %s\n' '$@' "$$module"; \
		(cd "$$module" && python3 "$(CHECK)" "$(if $(filter test,$@),unit,$(patsubst test-%,%,$@))") || exit $$?; \
	done

vuln:
	@rc=0; for module in $(MODULES); do \
		printf '\n[vuln] %s\n' "$$module"; \
		(cd "$$module" && python3 "$(CHECK)" vuln) || rc=$$?; \
	done; exit $$rc

release-check:
	@for target in modules lint test test-integration test-e2e test-live vuln cover fuzz bench; do \
		$(MAKE) "$$target" || exit $$?; \
	done

ifneq ($(filter integration/prompty,$(MODULES)),)
test-e2e: test-prompty-consumer
endif

test-prompty-consumer:
	cd testdata/prompty-consumer && python3 "$(CHECK)" consumer

release-abandon:
	@./scripts/release.sh abandon

# Check formatting and lint without modifying files.
lint:
	@golangci-lint config verify
	@for module in $(MODULES); do \
		printf '\n[lint] %s\n' "$$module"; \
		(cd "$$module" && golangci-lint fmt --diff && golangci-lint run --allow-serial-runners ./...) || exit $$?; \
	done

# Apply Go fixes, formatting and automatic lint fixes.
fix:
	@for module in $(MODULES); do \
		printf '\n[fix] %s\n' "$$module"; \
		(cd "$$module" && go fix ./... && golangci-lint fmt && golangci-lint run --fix ./...) || exit $$?; \
	done

# List all discovered modules used by tests and releases.
modules:
	@printf '%s\n' $(MODULES)

# Prepare and publish the next patch release after confirmation.
release-patch:
	@./scripts/release.sh patch "$$RELEASE_SOURCE"

# Prepare a breaking release; v2+ requires an import-path migration.
release:
	@./scripts/release.sh break "$$RELEASE_SOURCE"

# Inspect the saved release and remote refs.
release-inspect:
	@./scripts/release.sh inspect

# Resume the saved release without changing its version or candidate.
release-resume:
	@./scripts/release.sh resume

# Archive a successfully published and verified release.
release-finish:
	@./scripts/release.sh finish

.PHONY: setup build vet fmt check
setup:
	bash scripts/setup.sh

build vet fmt:
	@set -e; for module in $(MODULES); do \
		printf '\n[%s] %s\n' '$@' "$$module"; \
		(cd "$$module" && case "$@" in \
			fmt) go fmt ./... && golangci-lint fmt ./... ;; \
			*) go $@ -mod=readonly ./... ;; \
		esac); \
	done

# The published-baseline E2E uses a fresh module cache and needs network.
check:
	@set -e; for target in build vet lint test test-prompty-consumer; do \
		GOPROXY=off GOTOOLCHAIN=local $(MAKE) --no-print-directory "$$target"; \
	done

.PHONY: act compat
act:
	bash scripts/act.sh

compat:
	bash scripts/compat.sh
