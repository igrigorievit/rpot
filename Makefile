# Единая точка команд разработки и проверки.
GO ?= go

.PHONY: build test contract lint fmt tidy vulncheck cover e2e e2e-fleet

build:
	$(GO) build ./...

test:
	$(GO) test -race -count=1 ./...

contract:
	$(GO) test -tags=live -count=1 ./contract/

lint:
	golangci-lint run

fmt:
	gofmt -w cmd internal

tidy:
	$(GO) mod tidy
	$(GO) mod tidy -diff

vulncheck:
	govulncheck ./...

cover:
	$(GO) test -race -count=1 -coverprofile=coverage.out ./...
	$(GO) tool cover -func=coverage.out | tail -1

e2e:
	scripts/e2e.sh

e2e-fleet:
	scripts/e2e-fleet.sh
