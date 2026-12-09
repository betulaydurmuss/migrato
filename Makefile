BIN     := bin/migrato
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: build test test-db lint demo docker clean

build:
	go build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN) ./cmd/migrato

test:
	go test -race ./...

# Runs the tests that need PostgreSQL too. Point TEST_DB at a database
# the tests may create and drop tables in.
test-db:
	MIGRATO_TEST_DATABASE_URL=$(TEST_DB) go test -race -p 1 ./...

lint:
	golangci-lint run ./...

demo: build
	$(BIN) serve -demo

docker:
	docker build --build-arg VERSION=$(VERSION) -t migrato:$(VERSION) .

clean:
	rm -rf bin dist
