.POSIX:
# The repo's checks. `make all`, or plain `make`, is the whole gate, the one CI runs.
# `make quick` is the board's check: the same gate without -race, and with the product
# packages that did not change taken from Go's test cache.
# `make changed`, for use while working, tests what differs from origin/main and its importers.
.PHONY: all quick static test rules verify build changed

# The tests of the repo's own rules (AGENTS.md): `make rules` runs these packages,
# `make test` every other one.
RULE_PKGS = ./internal/archtest ./internal/stamp ./internal/testenv ./scripts
# The rule tests of internal/cli, a product package too: `make test` runs all of it.
CLI_RULES = ^(TestVocabularyListsEveryName|TestFlowHelpNamesEveryEdge|TestHelpFlagsMatchParser|TestCompatBoardRuns|TestCompatSurfaceParses|TestCompatFixtureIsFrozen)$$
# The same for internal/engine.
ENGINE_RULES = ^TestAgentOutputStaysLocal$$

# What `quick` drops, and nothing else.
TEST_RACE = -race
TEST_COUNT = -count=1
# Packages Go's test cache cannot judge, so they never come from it:
# - kit/runner: its tests build cmd/berimbau in a subprocess and run the Python runner, and
#   import none of internal/. A cached pass would survive an engine change.
# - internal/store/aimemory: its tests run whatever ai-memory binary is on PATH.
UNCACHED_PKGS = ./kit/runner ./internal/store/aimemory

# Where the tests put temporary files, the sub-makes' too.
export TMPDIR := $(shell scripts/test-tmp)

# A recipe, not prerequisites, so the order holds under -j.
# CI runs the same targets as parallel parts (.github/workflows/ci.yml).
# gate-summary ends a failed gate with the failing lines of every part, inside the last
# 32 KB a check's feedback keeps. `static` runs alone first, so its output is already last.
all:
	$(MAKE) static
	python3 -I scripts/gate-summary $(MAKE) -j4 --output-sync=target verify test-py test-uncached test-then-rules

static:
	@unformatted=$$(gofmt -l .) || exit 1; \
	if [ -n "$$unformatted" ]; then \
		echo "gofmt -l lists files that are not formatted (run gofmt -w on them):"; \
		echo "$$unformatted"; \
		exit 1; \
	fi
	GOOS=linux go vet ./...
	GOOS=darwin go vet ./...

quick:
	$(MAKE) all TEST_RACE= TEST_COUNT=

# The binary with its version, as `berimbau upgrade --from` builds it: the release tag
# on HEAD, or the last one, the commits since and the commit. `make build BIN=path`.
BIN = berimbau
build:
	v=$$(git describe --tags --abbrev=12 --match 'v[0-9]*' --exclude '*-*' HEAD) && \
	commit=$$(git rev-parse HEAD) && \
	go build -ldflags "-X berimbau/internal/engine.Version=$${v#v} -X berimbau/internal/engine.Commit=$$commit" -o "$(BIN)" ./cmd/berimbau

# The runner's Python unit tests and the uncached packages run beside the other packages'
# go test, so the slowest of them (kit/runner) does not start only after the rest ends.
# The Python tests are run by nothing else. The parts, and in `all` verify too, are parallel
# jobs of one sub-make: make waits for every job, so a failure leaves no process of the run
# behind, and --output-sync prints each part's output whole when the part ends.
# -trimpath keeps the checkout's directory out of the build ID, so one card's worktree
# uses what another's left in Go's cache.
.PHONY: test-go test-py test-uncached test-then-rules
test:
	$(MAKE) -j3 --output-sync=target test-go test-py test-uncached

test-go:
	all=$$(go list ./...) || exit 1; \
	apart=$$(go list $(RULE_PKGS) $(UNCACHED_PKGS)) || exit 1; \
	pkgs=$$(echo "$$all" | grep -vxF "$$apart") || exit 1; \
	go test $(TEST_RACE) $(TEST_COUNT) -trimpath $$pkgs

test-py:
	python3 -I -m unittest discover -s kit/runner -p test_runner.py

test-uncached:
	go test $(TEST_RACE) -count=1 -trimpath $(UNCACHED_PKGS)

# The gate's test part: the packages, then the rule tests, as one job beside the others.
test-then-rules:
	$(MAKE) test-go && $(MAKE) rules

# Never cached: these tests list packages and files with go and git, and run scripts.
rules:
	go test $(TEST_RACE) -count=1 -trimpath $(RULE_PKGS)
	go test $(TEST_RACE) -count=1 -trimpath -run '$(CLI_RULES)' ./internal/cli
	go test $(TEST_RACE) -count=1 -trimpath -run '$(ENGINE_RULES)' ./internal/engine

# The real binary: every scenario. CI splits them with VERIFY_SHARD=K/N; it is assigned
# here so an environment variable cannot shrink the local gate.
VERIFY_SHARD =
verify:
	scripts/verify $(if $(VERIFY_SHARD),--shard $(VERIFY_SHARD))

# Not the gate: no -race, vet, rules or verify.
changed:
	go run ./scripts/changed
