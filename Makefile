NODE_MAJOR := $(shell node -p "process.versions.node.split('.')[0]" 2>/dev/null)

.PHONY: verify check ci generate check-generated test-go test-ts web test-web sidecar chief test-sidecar test-keys release-files bump test-pi-result

verify:
	@if ! command -v node >/dev/null 2>&1; then echo "FAIL: make verify requires Node.js 22 or later and make; run: mise install"; exit 1; fi
	@if [ "$(NODE_MAJOR)" = "" ] || [ "$(NODE_MAJOR)" -lt 22 ]; then echo "FAIL: make verify requires Node.js 22 or later and make (found: $$(node --version 2>/dev/null || echo missing)); run: mise install"; exit 1; fi
	node scripts/check-template.mjs
	node --test test/*.test.mjs
	@if [ ! -d node_modules ]; then echo "FAIL: run npm ci first (TypeScript generator and tests)"; exit 1; fi
	./scripts/check-generated.sh
	$(MAKE) --no-print-directory web test-go test-ts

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
	node_modules/.bin/tsc -p web
	node --test 'ts/schema/test/*.test.ts' 'sidecar/test/*.test.ts' 'chief/test/*.test.ts' 'web/test/*.test.ts'

# Builds the web app, which the next build of hubd takes in.
web:
	node web/build.mjs

# Runs the built web app in a browser. CHROME is its path, without it the machine's Chrome is used.
test-web: web
	go build -o web/dist/scripted-hub ./web/test/browser/hub
	SCRIPTED_HUB=web/dist/scripted-hub node --test 'web/test/browser/*.test.ts'

# Builds the sidecar's single executable for this platform in sidecar/dist/.
sidecar:
	node sidecar/build/sea.mjs

# Builds what a release has for the service of the chief in chief/dist/.
chief:
	node chief/build.mjs

# Runs the session tests against a copy of that executable outside the
# repository, with no Node in the PATH and no node_modules in reach. That copy
# is readable: tests with model keys make one from it that is not.
test-sidecar: sidecar
	go test -c -o sidecar/dist/session.test ./internal/runner/session
	@dir=$$(mktemp -d) && trap 'rm -rf "$$dir"' EXIT && cp sidecar/dist/constellation-sidecar "$$dir" && \
		cd internal/runner/session && PATH=/usr/bin:/bin SIDECAR_CMD="$$dir/constellation-sidecar" "$(CURDIR)/sidecar/dist/session.test" -test.v

# Runs the tests with model keys as on a real host, from source and with the
# executable: root owns all files. Needs sudo, and replaces KEYS_DIR.
KEYS_DIR := /srv/constellation-test-keys
KEYS_TEST := go test -count=1 -v -run '^Test(Commands|Start)' ./internal/runner/session
test-keys: sidecar
	sudo rm -rf $(KEYS_DIR)
	sudo install -d -m 0755 $(KEYS_DIR)
	sudo cp -r package.json node_modules chief schema sidecar ts web $(KEYS_DIR)
	sudo chmod -R u=rwX,go=rX $(KEYS_DIR)
	sudo install -m 0711 "$$(node -p process.execPath)" $(KEYS_DIR)/node
	sudo install -m 0711 sidecar/dist/constellation-sidecar $(KEYS_DIR)
	SIDECAR_KEYS_CMD="$(KEYS_DIR)/node --disable-sigusr1 --no-global-search-paths $(KEYS_DIR)/sidecar/src/main.ts" $(KEYS_TEST)
	SIDECAR_KEYS_CMD=$(KEYS_DIR)/constellation-sidecar $(KEYS_TEST)

# Builds the archive of a release for this platform in dist/, as the release workflow does
# (ADR-0027). It publishes nothing. A VERSION that is no tag is never taken for a release.
VERSION := local
release-files:
	./scripts/release.sh "$(VERSION)"

# Makes and pushes the tag of the next release. For the owner only, at a terminal.
bump:
	./scripts/bump.sh

# Asks a real model of pi for 20 reviews, each in a sandbox, and says how many come back in
# the right form. It costs money. MODEL is provider/id, and KEYS the file auth.json of pi.
test-pi-result: sidecar
	PI_TRIAL_MODEL="$(MODEL)" PI_TRIAL_KEYS="$(KEYS)" SANDBOX_TESTS=required SIDECAR_CMD="$(CURDIR)/sidecar/dist/constellation-sidecar" \
		go test -count=1 -timeout 0 -v -run '^TestPiReviews$$' ./internal/runner/executor

ci: verify
	@if [ -n "$(BASE)" ]; then node scripts/check-corrections.mjs --base "$(BASE)"; fi

# Hooks of installed add-ons (see addons/).
-include changelog.mk
