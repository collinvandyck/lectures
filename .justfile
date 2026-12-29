default: build

build:
    go build -o bin/lectures ./cmd/lectures

serve: build
    bin/lectures serve

# Starts the local Kokoro speech server, or restarts it if it already exists.
kokoro:
    scripts/kokoro

lint: lint-go lint-js lint-sh

lint-go:
    scripts/lint-go

lint-js *args:
    scripts/lint-js {{args}}

lint-sh:
    shellcheck scripts/*
    shfmt -d scripts

test: test-go test-js

test-go:
    go test ./...

test-js:
    scripts/test-js

# Runs the test that needs a real Temporal server. The SDK downloads the Temporal CLI for it.
test-temporal:
    LECTURES_TEMPORAL_TEST=1 go test -count=1 -run TestRunnerAgainstDevServer ./internal/flow/

# Builds the container image locally as lectures:dev.
docker-build:
    docker build -t lectures:dev .
