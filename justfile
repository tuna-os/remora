# TunaOS local task surface. CI runs the same fast validation through `just check`.
set shell := ["bash", "-euo", "pipefail", "-c"]

default:
    @just --list

check: fmt-check lint test

fmt:
    gofmt -w $(find . -name '*.go' -not -path './vendor/*')

fmt-check:
    test -z "$(gofmt -l $(find . -name '*.go' -not -path './vendor/*'))"

lint:
    go vet ./...

test:
    go test ./... -count=1

build:
    go build ./...

e2e:
    bash tests/e2e/run.sh

# Mutation-test the core packages; fails below the efficacy threshold documented in CONTRIBUTING.md.
mutate:
    go run github.com/go-gremlins/gremlins/cmd/gremlins@v0.10.1 unleash --threshold-efficacy 90 ./internal/resolve ./internal/manifest ./internal/buildplan
