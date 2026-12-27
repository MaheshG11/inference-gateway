# inference-gateway

One HTTP endpoint in front of a pool of chat nodes. Written in Go; the only
direct dependency is the Prometheus client library.

- **Load balancing:** requests are spread over the nodes, with a limit per node
- **Waiting line:** requests wait for a free node; beyond a limit they get a 503
- **Retry:** up to 3 attempts on connection errors, 429 and 5xx
- **Streaming:** server-sent events are flushed as they arrive
- **Keys:** clients use gateway keys, which are never sent to the nodes
- **Metrics:** Prometheus metrics and a ready-made Grafana dashboard
- **Logs:** one JSON line per request, never including prompts or keys

## Run

```sh
cp config.example.json config.json   # then edit
export GATEWAY_API_KEYS=dev-key      # comma-separated
make run
```

Without `GATEWAY_API_KEYS` the gateway only starts on a loopback address.

```sh
curl http://localhost:8080/v1/chat/completions -H "Authorization: Bearer dev-key" \
  -d '{"model":"my-model","messages":[{"role":"user","content":"Hello"}]}'
```

## API

| Endpoint | Handled by |
|---|---|
| `POST /v1/chat/completions` | a chat node |
| `POST /v1/messages`, `POST /v1/messages/count_tokens` | a chat node |
| `POST /v1/auth/signup`, `/v1/auth/login`, `/v1/auth/sessions` | the auth node; no gateway key |
| `GET /v1/models` | the gateway; empty for now |
| `GET /healthz` | the gateway; liveness, no auth |

Path, query and body are passed to the node unchanged.

## Config

```json
"chat": {
  "max_waiting": 100,
  "nodes": [
    { "name": "chat-1", "url": "http://127.0.0.1:8001", "slots": 4 }
  ]
},
"auth": { "url": "http://127.0.0.1:8101" }
```

`slots` is how many requests a node handles at once. `url` has no `/v1`, because
the client's path is appended. Any node may get any request, so all nodes must
serve the same models.

Optional: `listen` (`127.0.0.1:8080`), `metrics_listen` (`127.0.0.1:9091`),
`max_body_bytes` (32 MiB),
`response_header_timeout_seconds` (600).

With `"stream": true` the answer is passed on as it arrives, so a stream that
breaks midway is closed, not retried. Otherwise the gateway reads the whole
answer first and can retry it.

There is one auth node. Its requests are never retried, because a repeated
sign-up could run twice, and fail with 502 after 10 seconds. It is the only node
that gets the client's cookies, and the only one that may set them. The auth
routes are open to anyone, so the auth node must limit password guessing.

## Monitoring

```sh
./monitoring/install.sh
```

This installs Prometheus and Grafana for your user (Linux amd64, no root) and
starts them as systemd user services that use the config in `monitoring/`.
Both listen on loopback only.

- Dashboard: http://localhost:3000/d/inference-gateway (first login `admin` / `admin`)
- Prometheus: http://localhost:9090
- Logs: `journalctl --user -u grafana -u prometheus`
- After editing `prometheus.yml`: `systemctl --user reload prometheus`
- After moving this repo: run `install.sh` again

Binaries go to `~/.local/opt`, data to `~/.local/share/inference-gateway`
(metrics are kept for 30 days).

The gateway serves `/metrics` without authentication on `metrics_listen`,
separate from the public API. Set it to `""` to turn it off.

| Metric | Labels |
|---|---|
| `gateway_requests_total` | route, model, code |
| `gateway_request_duration_seconds` | route, model |
| `gateway_time_to_first_byte_seconds` | route, model, provider |
| `gateway_upstream_attempts_total` | provider, model, code |
| `gateway_broken_responses_total` | provider, model |
| `gateway_requests_in_flight` | |

For now `model` holds the pool name (`chat`) and `provider` the node name. Both
are empty for requests that never got a node.

## Develop

`make check` runs formatting, vet and tests. `make test` uses the race detector
(needs a C compiler).
