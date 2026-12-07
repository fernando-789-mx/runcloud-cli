.PHONY: build test generate check sync

build:
	go build -ldflags "-s -w" -o bin/runcloud ./cmd/runcloud

test:
	go vet ./...
	go test ./...
	go test -tags osusergo ./internal/config/

generate:
	go generate ./...

# Fails when the generated catalog or risk table is stale.
check:
	go run ./tools/gen -check

# Refresh spec/fragments from the RunCloud docs. Review the diff.
sync:
	go run ./tools/specsync
