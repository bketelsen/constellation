NODE_MAJOR := $(shell node -p "process.versions.node.split('.')[0]" 2>/dev/null)

.PHONY: verify check ci generate check-generated test-go test-ts sidecar test-sidecar

verify:
	@if ! command -v node >/dev/null 2>&1; then echo "FAIL: make verify requires Node.js 22 or later and make; run: mise install"; exit 1; fi
	@if [ "$(NODE_MAJOR)" = "" ] || [ "$(NODE_MAJOR)" -lt 22 ]; then echo "FAIL: make verify requires Node.js 22 or later and make (found: $$(node --version 2>/dev/null || echo missing)); run: mise install"; exit 1; fi
	node scripts/check-template.mjs
	node --test test/*.test.mjs
	@if [ ! -d node_modules ]; then echo "FAIL: run npm ci first (TypeScript generator and tests)"; exit 1; fi
	./scripts/check-generated.sh
	$(MAKE) --no-print-directory test-go test-ts

check: verify

# Regenerates pkg/schema (Go) and ts/schema/src (TypeScript) from schema/.
generate:
	./scripts/generate.sh

# Fails when the committed generated code is stale or incomplete.
check-generated:
	./scripts/check-generated.sh

test-go:
	go vet ./...
	go test ./...

test-ts:
	node_modules/.bin/tsc -p .
	node --test 'ts/schema/test/*.test.ts' 'sidecar/test/*.test.ts'

# Builds the sidecar's single executable for this platform in sidecar/dist/.
sidecar:
	node sidecar/build/sea.mjs

# Runs the session tests against a copy of that executable outside the
# repository, with no Node in the PATH and no node_modules in reach. That copy
# is readable: tests with model keys make one from it that is not.
test-sidecar: sidecar
	go test -c -o sidecar/dist/session.test ./internal/runner/session
	@dir=$$(mktemp -d) && trap 'rm -rf "$$dir"' EXIT && cp sidecar/dist/constellation-sidecar "$$dir" && \
		cd internal/runner/session && PATH=/usr/bin:/bin SIDECAR_CMD="$$dir/constellation-sidecar" "$(CURDIR)/sidecar/dist/session.test" -test.v

ci: verify
	@if [ -n "$(BASE)" ]; then node scripts/check-corrections.mjs --base "$(BASE)"; fi

# Hooks of installed add-ons (see addons/).
-include changelog.mk
