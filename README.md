# inference-gateway

One HTTP endpoint in front of a pool of chat nodes. Written in Go; the direct
dependencies are the Prometheus client library, the Postgres driver pgx, Scylla's
version of the driver gocql, and golang.org/x/crypto.

- **Load balancing:** requests are spread over the nodes, with a limit per node
- **Waiting line:** requests wait for a free node; beyond a limit they get a 503
- **Retry:** up to 3 attempts on connection errors, 429 and 5xx
- **Streaming:** server-sent events are flushed as they arrive
- **Sessions:** chat needs a logged-in user and a chat session of that user
- **Metrics:** Prometheus metrics and a ready-made Grafana dashboard
- **Logs:** one JSON line per request, never including prompts, keys or tokens

## Start everything

The whole system on one Linux machine with an NVIDIA GPU, Docker, Go and Postgres.
The sections below explain each part.

### Once

Let Docker use the GPU, with the
[NVIDIA Container Toolkit](https://docs.nvidia.com/datacenter/cloud-native/container-toolkit/latest/install-guide.html).
These commands are for Ubuntu and Debian; the restart stops running containers:

```sh
curl -fsSL https://nvidia.github.io/libnvidia-container/gpgkey | sudo gpg --dearmor -o /usr/share/keyrings/nvidia-container-toolkit-keyring.gpg
curl -sL https://nvidia.github.io/libnvidia-container/stable/deb/nvidia-container-toolkit.list | sed 's#deb https://#deb [signed-by=/usr/share/keyrings/nvidia-container-toolkit-keyring.gpg] https://#g' | sudo tee /etc/apt/sources.list.d/nvidia-container-toolkit.list
sudo apt-get update
sudo apt-get install -y nvidia-container-toolkit
sudo nvidia-ctk runtime configure --runtime=docker
sudo systemctl restart docker
docker run --rm --gpus all ubuntu nvidia-smi   # must list the GPU
```

Create the database, the config and the programs, and download the model:

```sh
sudo -u postgres createuser -P gateway         # asks for a new password
sudo -u postgres createdb -O gateway gateway
cp config.example.json config.json
make build
make vllm-download
```

### Every time

1. The model and Scylla. Both commands wait until everything is ready. There is no
   router yet, so one model server is enough:

   ```sh
   docker compose -f vllm/docker-compose.yml up -d --wait vllm-1
   make scylla-up
   ```

2. The auth worker, in its own terminal. Characters such as `@` or `/` in the password
   must be percent-encoded:

   ```sh
   export DATABASE_URL='postgres://gateway:PASSWORD@localhost:5432/gateway'
   ./bin/authworker
   ```

3. Three chat workers, each in its own terminal, with the ports 8001, 8002 and 8003:

   ```sh
   export SCYLLA_HOSTS=172.28.42.11,172.28.42.12,172.28.42.13
   export ROUTER_URL=http://127.0.0.1:8301      # the model server itself, for now
   ./bin/chatworker -listen 127.0.0.1:8001
   ```

4. The gateway, in its own terminal:

   ```sh
   make run
   ```

### Try it

Use `localhost`, not another name: the login cookie needs HTTPS anywhere else.

```sh
U=http://localhost:8080
LOGIN='{"email":"test@example.com","password":"test-password"}'
curl $U/v1/auth/signup -d "$LOGIN"
curl -c /tmp/cookies $U/v1/auth/login -d "$LOGIN"
ID=$(curl -s -b /tmp/cookies -X POST $U/v1/chat/sessions | jq -r .session_id)

ask() { curl -N -b /tmp/cookies "$U/v1/chat/completions?session_id=$ID" \
  -d "{\"model\":\"Qwen/Qwen3-1.7B\",\"stream\":true,\"messages\":[{\"role\":\"user\",\"content\":\"$1\"}]}"; }
ask "My name is Sam. Say hello."
ask "What is my name?"                          # needs the history
```

The answers arrive in many small `data:` lines. This shows what was stored, newest first:

```sh
docker compose -f scylla/docker-compose.yml exec scylla-1 cqlsh 172.28.42.11 \
  -e "SELECT seq, role, status, content FROM chat.messages WHERE session_id='$ID'"
```

### Stop

Press Ctrl+C in the terminals, the gateway first. Then:

```sh
make vllm-down
make scylla-down     # keeps the data
```

If the model server does not start, look at
`docker compose -f vllm/docker-compose.yml logs vllm-1`.

## Run only the gateway

```sh
cp config.example.json config.json   # then edit
export GATEWAY_API_KEYS=dev-key      # comma-separated
make run
```

Gateway keys are only used for `/v1/models`. Without them the gateway only
starts on a loopback address.

```sh
curl 'http://localhost:8080/v1/chat/completions?session_id=ID' -b 'user_token=TOKEN' \
  -d '{"model":"my-model","messages":[{"role":"user","content":"Hello"}]}'
```

## API

| Endpoint | Handled by |
|---|---|
| `POST /v1/chat/sessions` | a chat node; needs a login |
| `POST /v1/chat/completions` | a chat node; needs a login and a chat session |
| `POST /v1/messages`, `POST /v1/messages/count_tokens` | a chat node; needs a login and a chat session |
| `POST /v1/auth/signup`, `/v1/auth/login`, `/v1/auth/logout` | the auth node; no gateway key |
| `GET /v1/models` | the gateway; needs a gateway key; empty for now |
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

### Logins and chat sessions

The auth node only knows users and logins. Every chat request needs the cookie
`user_token`, which it sets at login. The gateway asks it whose token that is,
with `GET /v1/auth/verify` and the cookie:

| Auth node answers | Client gets |
|---|---|
| 200 and `{"user_id": "ID", "expires_in": SECONDS}` | the chat node's answer |
| 401, not logged in | 401 |
| anything else, or nothing | 502 |

A 200 is remembered for `auth.session_ttl_seconds` (300), or until the login
expires if that is sooner. A logout through this
gateway ends that at once, but blocking a user can take that long to reach chat.
`auth.session_cache_gb` (0.1) limits the memory for it.

Chat nodes get the user's ID in the header `X-User-Id`, never the token. The
gateway replaces that header if a client sends it.

Every chat request also needs one `session_id` in the URL. The gateway asks any
chat node whose session that is, with `GET /v1/chat/sessions/ID`:

| Chat node answers | Client gets |
|---|---|
| 200 and `{"user_id": "ID"}`, the same user | the chat answer |
| 200, another user | 403 |
| 404, no such session | 404 |
| anything else, or nothing | 502 |

An owner never changes, so a 200 is remembered without expiry.
`chat_session_cache_gb` (0.1) limits the memory; when it is full, the session used
longest ago is dropped and asked for again when needed.

## Workers

```sh
make build
export DATABASE_URL='postgres://USER:PASSWORD@localhost:5432/NAME'
./bin/authworker                          # 127.0.0.1:8101
make scylla-up                            # see Scylla below
export SCYLLA_HOSTS=172.28.42.11,172.28.42.12,172.28.42.13
export ROUTER_URL=http://127.0.0.1:8201   # without /v1
./bin/chatworker                          # 127.0.0.1:8001
./bin/chatworker -listen 127.0.0.1:8002   # one per node in the config
```

The auth worker needs Postgres 13 or newer and creates its tables at the start.
Sign-up and login take `{"email": "...", "password": "..."}`:

| Route | Answers |
|---|---|
| sign-up | 201 with the `user_id`; 409 if the email is used; 400 if it is not valid or the password has fewer than 8 characters |
| login | 200 and the cookie `user_token`; 401 if the email or password is wrong or the user is blocked |
| logout | 204, and removes the cookie |

A login lasts 7 days. A user can be logged in on 5 devices; one more ends the
oldest login. The cookie is only sent over HTTPS, or to localhost.

The chat worker needs Scylla and creates its keyspace `chat` and the tables at the
start. `SCYLLA_HOSTS` names some of the nodes; one that is up is enough to find the
others. The keyspace keeps 3 copies of every row, so the cluster needs at least 3 nodes.

| Route | Answers |
|---|---|
| `POST /v1/chat/sessions` | 201 with the `session_id` |
| `GET /v1/chat/sessions/ID` | 200 with the `user_id` of the owner; 404 if there is no such session; only for the gateway |
| `POST /v1/chat/completions` | the model's answer, streamed if the request asks for it |

`ROUTER_URL` is the router, which will pass each request on to one of the vLLM model
servers. It does not exist yet; until then the address of a single vLLM server works too,
because both speak the OpenAI chat format. It gets no key, so only the chat workers
should be able to reach it.

A chat request holds only the user's new message; the worker puts the latest stored ones
of the session before it, at most `-history-messages` (50). Use the same number for every
chat worker.

The question is stored when the model starts to answer, and the answer when it ends. If it
breaks off or the user leaves, the part that arrived is stored as `cut_off`. A question
that got no answer is not sent to the model again. One message can have at most 1 MiB.

Both workers trust their caller, so only the gateway should be able to reach them.
Chat workers support only the OpenAI format.

## Scylla

`internal/chatdb` stores chat sessions and messages in ScyllaDB, with the tables in
`schema.cql`. For development, Docker runs a cluster of 3 nodes on this machine:

```sh
make scylla-up       # starts it and waits until it is ready
make scylla-status   # UN means up and normal
make scylla-down     # stops it and keeps the data
```

The nodes are at 172.28.42.11 to .13, port 9042, reachable only from this machine
and without a password.

## Model servers

vLLM serves an open model with the OpenAI API. For development, Docker runs two
servers on this machine's NVIDIA GPU, both with the small model `Qwen/Qwen3-1.7B`:

```sh
make vllm-download   # once: vLLM (10 GB, 37 GB on disk) and the model (4 GB)
make vllm-up         # starts both and waits until they are ready
make vllm-status     # state of the servers and memory used on the GPU
make vllm-down       # stops them and keeps the model
```

They are at `http://127.0.0.1:8301` and `:8302`, reachable only from this machine and
without a key. Requests must name the model:

```sh
curl http://127.0.0.1:8301/v1/chat/completions -H 'Content-Type: application/json' \
  -d '{"model":"Qwen/Qwen3-1.7B","messages":[{"role":"user","content":"Hello"}]}'
```

Docker needs the
[NVIDIA Container Toolkit](https://docs.nvidia.com/datacenter/cloud-native/container-toolkit/latest/install-guide.html)
to use the GPU. The model, its limits and the share of the GPU memory for each server
are set in `vllm/docker-compose.yml`.

A chat can have at most 8192 tokens, with its history and the answer; vLLM refuses a
longer one with a 400.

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

The user database tests need Postgres 13 or newer and are skipped without it.
They work in a temporary schema of their own and remove it afterwards:

```sh
export TEST_DATABASE_URL='postgres://USER:PASSWORD@localhost:5432/NAME'
```

The chat database tests need the Scylla cluster and are skipped without it. They
use a temporary keyspace in the same way:

```sh
make scylla-up
export TEST_SCYLLA_HOSTS=172.28.42.11,172.28.42.12,172.28.42.13
```
