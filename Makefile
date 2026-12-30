BINARY ?= bin/magic-bot
GO ?= go
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS ?= -s -w

.PHONY: build test race vet fmt fmt-check check run smoke docker docker-run clean web-deps web-build web-dev

build:
	$(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BINARY) ./cmd/magic-bot

web-deps:
	cd web && npm install

web-build:
	cd web && npm run build

web-dev:
	cd web && npm run dev

test:
	$(GO) test -timeout 180s ./...

race:
	$(GO) test -race -timeout 300s ./...

vet:
	$(GO) vet ./...

fmt:
	gofmt -w .

fmt-check:
	@out=$$(gofmt -l .); if [ -n "$$out" ]; then echo "gofmt needed for:"; echo "$$out"; exit 1; fi

check: fmt-check vet test

run: build
	./$(BINARY) -config config.json

smoke: build
	python scripts/smoke.py --bin ./$(BINARY)

docker:
	docker build -t magic-bot:$(VERSION) .

clean:
	rm -rf bin
