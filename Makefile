.PHONY: build run test check scylla-up scylla-down scylla-status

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

SCYLLA = docker compose -f scylla/docker-compose.yml

# Waits until all 3 nodes are ready.
scylla-up:
	$(SCYLLA) up -d --wait

# Keeps the data.
scylla-down:
	$(SCYLLA) down

scylla-status:
	$(SCYLLA) exec scylla-1 nodetool status
