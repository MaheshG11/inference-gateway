.PHONY: build run test check scylla-up scylla-down scylla-status vllm-download vllm-up vllm-down vllm-status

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

VLLM = docker compose -f vllm/docker-compose.yml

# Needed once, and again after changing the model.
vllm-download:
	$(VLLM) run --rm download

# Waits until both servers have loaded the model.
vllm-up:
	$(VLLM) up -d --wait

# Keeps the downloaded model.
vllm-down:
	$(VLLM) down

vllm-status:
	$(VLLM) ps
	nvidia-smi --query-gpu=memory.used,memory.total,utilization.gpu --format=csv
