.PHONY: all build up down test lint chaos bench clean

all: build

build:
	@echo "==> Building Gatekeeper binaries..."
	mkdir -p bin
	go build -o bin/gatekeeper ./cmd/gatekeeper
	go build -o bin/mockprovider ./cmd/mockprovider

up:
	@echo "==> Starting Gatekeeper multi-instance stack via Docker Compose..."
	docker compose up -d

down:
	@echo "==> Stopping Gatekeeper stack..."
	docker compose down

test:
	@echo "==> Running Go unit and integration tests with race detector..."
	go test -race -v ./...

lint:
	@echo "==> Linting Gatekeeper Go codebase..."
	@if command -v golangci-lint >/dev/null 2>&1; then golangci-lint run; else go vet ./...; fi

chaos: build
	@echo "==> Running Gatekeeper chaos failure scenarios..."
	go test -race -v ./tests/chaos -run TestChaos

bench: build
	@echo "==> Running Gateway latency overhead benchmark..."
	go test -bench=BenchmarkGatewayOverhead -benchmem ./benchmarks

clean:
	rm -rf bin/
