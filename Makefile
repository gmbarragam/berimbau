.POSIX:
# The repo's checks. `make all`, or plain `make`, is the whole gate, the one CI runs.
.PHONY: all test rules verify

# The tests of the repo's own rules (AGENTS.md): `make rules` runs these packages,
# `make test` every other one.
RULE_PKGS = ./internal/archtest ./internal/guard ./internal/stamp ./internal/testenv ./scripts
# The rule tests of internal/cli, a product package too: `make test` runs all of it.
CLI_RULES = ^(TestVocabularyListsEveryName|TestFlowHelpNamesEveryEdge)$$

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

# The runner's Python unit tests run beside go test: nothing else runs them.
test:
	all=$$(go list ./...) || exit 1; \
	rules=$$(go list $(RULE_PKGS)) || exit 1; \
	pkgs=$$(echo "$$all" | grep -vxF "$$rules") || exit 1; \
	py=$$(mktemp) || exit 1; \
	trap 'rm -f "$$py"' EXIT; \
	python3 -I -m unittest discover -s kit/runner -p test_runner.py >"$$py" 2>&1 & \
	pypid=$$!; \
	go test -race -count=1 $$pkgs || { kill "$$pypid" 2>/dev/null; exit 1; }; \
	wait "$$pypid" || { echo "kit/runner/test_runner.py failed:"; cat "$$py"; exit 1; }

rules:
	go test -race -count=1 $(RULE_PKGS)
	go test -race -count=1 -run '$(CLI_RULES)' ./internal/cli

# The real binary: every scenario.
verify:
	scripts/verify
