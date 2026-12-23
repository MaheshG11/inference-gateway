# inference-gateway

One HTTP endpoint in front of several LLM providers. Written in Go; the only
direct dependency is the Prometheus client library.

- **Routing:** public model names map to provider models in the config
- **Fallback:** the next target is tried on connection errors, 429 and 5xx
- **Streaming:** server-sent events are flushed as they arrive
- **Keys:** clients use gateway keys; provider keys stay on the server
- **Metrics:** Prometheus metrics and a ready-made Grafana dashboard
- **Logs:** one JSON line per request, never including prompts or keys

## Run

```sh
cp config.example.json config.json   # then edit
export ANTHROPIC_API_KEY=...         # whatever your config's api_key_env names
export GATEWAY_API_KEYS=dev-key      # comma-separated
make run
```

Every `api_key_env` in the config must be set, so remove providers you don't use.
Without `GATEWAY_API_KEYS` the gateway only starts on a loopback address.

```sh
curl http://localhost:8080/v1/messages \
  -H "x-api-key: dev-key" -H "anthropic-version: 2023-06-01" \
  -H "content-type: application/json" \
  -d '{"model":"claude-opus-5-6","max_tokens":16000,"messages":[{"role":"user","content":"Hello"}]}'
```

## API

| Endpoint | Provider type |
|---|---|
| `POST /v1/chat/completions` | `openai` (any OpenAI-compatible server: vLLM, Ollama, ...) |
| `POST /v1/messages`, `POST /v1/messages/count_tokens` | `anthropic` |
| `GET /v1/models` | configured models, OpenAI format |
| `GET /healthz` | liveness, no auth |

Requests are passed through in the provider's own format; only `model` is
rewritten. The gateway does not translate between formats, so a model's targets
must all have the same provider type.

## Config

`base_url` follows each SDK's convention: with `/v1` for `openai`, without it
for `anthropic`. Targets are tried in order:

```json
"chat": [
  { "provider": "gpu-1", "model": "my-model" },
  { "provider": "gpu-2", "model": "my-model" }
]
```

Optional: `listen` (`127.0.0.1:8080`), `metrics_listen` (`127.0.0.1:9091`),
`max_body_bytes` (32 MiB),
`response_header_timeout_seconds` (600).

Fallback happens only before a response starts. A stream that breaks midway is
closed, not retried.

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

`model` is the public name from the config, and is empty for requests rejected
before routing.

## Develop

`make check` runs formatting, vet and tests. `make test` uses the race detector
(needs a C compiler).
