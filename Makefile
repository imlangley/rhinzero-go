BINARY    := rhinzero
PKG       := ./cmd/rhinzero
BUILDINFO := github.com/imlangley/rhinzero-go/internal/buildinfo
VERSION   ?= dev
COMMIT    ?= $(shell git rev-parse --short=12 HEAD 2>/dev/null || echo unknown)
DATE      ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || echo unknown)
LDFLAGS   := -s -w -X $(BUILDINFO).Version=$(VERSION) -X $(BUILDINFO).Commit=$(COMMIT) -X $(BUILDINFO).Date=$(DATE)

.PHONY: run build build-linux test vet fmt lint hooks release-dry clean

run:
	go run $(PKG)

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/$(BINARY) $(PKG)

build-linux:
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/$(BINARY)-linux-amd64 $(PKG)

test:
	go test -shuffle=on ./...

vet:
	go vet ./...

fmt:
	gofmt -s -w .

lint:
	golangci-lint run

hooks:
	git config core.hooksPath .githooks

release-dry:
	goreleaser release --snapshot --clean

clean:
	rm -rf dist coverage.txt coverage.html
