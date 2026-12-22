# The core is plain Go. Only the race detector needs a C compiler.
export CGO_ENABLED = 0

.PHONY: build test race check live

build:
	go build -trimpath -o bin/veqri ./cmd/veqri

test:
	go test ./cmd/... ./internal/...

race: export CGO_ENABLED = 1
race: export SDKROOT = $(shell xcrun --show-sdk-path 2>/dev/null)
race:
	go test -race ./cmd/... ./internal/...

check:
	@test -z "$$(gofmt -l cmd internal)" || { gofmt -l cmd internal; exit 1; }
	go vet ./cmd/... ./internal/...
	go test ./cmd/... ./internal/...

# Talks to the installed agents, the speech model and the services on the
# internet, and uses a little of the agents' quota.
live:
	VEQRI_LIVE=1 go test -count=1 -p 1 -v -run Live ./cmd/... ./internal/...
