.PHONY: build run test check

build:
	go build -o bin/ ./cmd/...

run: build
	./bin/gateway -config config.json

test:
	go test -race ./...

check:
	test -z "$$(gofmt -l .)"
	go vet ./...
	go test ./...
