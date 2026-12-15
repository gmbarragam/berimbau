.POSIX:
# The repo's checks. `make all`, or plain `make`, is the whole gate, the one CI runs.
# `make quick` is the board's check: the same gate without -race, and with the product
# packages that did not change taken from Go's test cache.
# `make changed`, for use while working, tests what differs from origin/main and its importers.
.PHONY: all quick test rules verify build changed

# The tests of the repo's own rules (AGENTS.md): `make rules` runs these packages,
# `make test` every other one.
RULE_PKGS = ./internal/archtest ./internal/stamp ./internal/testenv ./scripts
# The rule tests of internal/cli, a product package too: `make test` runs all of it.
CLI_RULES = ^(TestVocabularyListsEveryName|TestFlowHelpNamesEveryEdge|TestCompatBoardRuns|TestCompatSurfaceParses|TestCompatFixtureIsFrozen)$$

# What `quick` drops, and nothing else.
TEST_RACE = -race
TEST_COUNT = -count=1
# Packages Go's test cache cannot judge, so they never come from it:
# - kit/runner: its tests build cmd/berimbau in a subprocess and run the Python runner, and
#   import none of internal/. A cached pass would survive an engine change.
# - internal/store/aimemory: its tests run whatever ai-memory binary is on PATH.
UNCACHED_PKGS = ./kit/runner ./internal/store/aimemory

# A recipe, not prerequisites, so the order holds under -j.
all:
	@unformatted=$$(gofmt -l .) || exit 1; \
	if [ -n "$$unformatted" ]; then \
		echo "gofmt -l lists files that are not formatted (run gofmt -w on them):"; \
		echo "$$unformatted"; \
		exit 1; \
	fi
	GOOS=linux go vet ./...
	GOOS=darwin go vet ./...
	$(MAKE) test
	$(MAKE) rules
	$(MAKE) verify

# Its temp dirs are in memory where the machine has /dev/shm: the tests fsync and delete
# many small trees, and packages side by side on one disk stall each other. `make all`
# keeps the disk, and so does `make quick QUICK_TMPDIR=`.
QUICK_TMPDIR = /dev/shm
# scripts/quick-tmpdir says whether it can be used.
quick:
	$(MAKE) all TEST_RACE= TEST_COUNT= $$(sh scripts/quick-tmpdir "$(QUICK_TMPDIR)")

# The binary with its version, as `berimbau upgrade --from` builds it: the release tag
# on HEAD, or the last one, the commits since and the commit. `make build BIN=path`.
BIN = berimbau
build:
	v=$$(git describe --tags --abbrev=12 --match 'v[0-9]*' --exclude '*-*' HEAD) && \
	commit=$$(git rev-parse HEAD) && \
	go build -ldflags "-X berimbau/internal/engine.Version=$${v#v} -X berimbau/internal/engine.Commit=$$commit" -o "$(BIN)" ./cmd/berimbau

# The runner's Python unit tests run beside go test: nothing else runs them.
# -trimpath keeps the checkout's directory out of the build ID, so one card's worktree
# uses what another's left in Go's cache.
test:
	all=$$(go list ./...) || exit 1; \
	apart=$$(go list $(RULE_PKGS) $(UNCACHED_PKGS)) || exit 1; \
	pkgs=$$(echo "$$all" | grep -vxF "$$apart") || exit 1; \
	py=$$(mktemp) || exit 1; \
	trap 'rm -f "$$py"' EXIT; \
	python3 -I -m unittest discover -s kit/runner -p test_runner.py >"$$py" 2>&1 & \
	pypid=$$!; \
	go test $(TEST_RACE) $(TEST_COUNT) -trimpath $$pkgs || { kill "$$pypid" 2>/dev/null; exit 1; }; \
	go test $(TEST_RACE) -count=1 -trimpath $(UNCACHED_PKGS) || { kill "$$pypid" 2>/dev/null; exit 1; }; \
	wait "$$pypid" || { echo "kit/runner/test_runner.py failed:"; cat "$$py"; exit 1; }

# Never cached: these tests list packages and files with go and git, and run scripts.
rules:
	go test $(TEST_RACE) -count=1 -trimpath $(RULE_PKGS)
	go test $(TEST_RACE) -count=1 -trimpath -run '$(CLI_RULES)' ./internal/cli

# The real binary: every scenario.
verify:
	scripts/verify

# Not the gate: no -race, vet, rules or verify.
changed:
	go run ./scripts/changed
