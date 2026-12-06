# Project 01 — Go CDN Node Control

Status: **P0 initial slice implemented; P1–P3 are not implemented.** This is a local learning project, not a production CDN control plane.

## Scope delivered in P0

- Go HTTP control service using the standard library.
- SQLite persistence with an embedded, versioned initial migration.
- Node registration with a server-issued Agent session ID.
- Idempotent registration requests that survive process restart.
- Re-registration with a new registration ID rotates the session; replaying an older registration ID does not reactivate it.
- Separate node-scoped Agent credentials and administrator credentials.
- Admin-only node detail and filtered/paginated list APIs.
- Request size/content-type/unknown-field validation, bounded database contexts, loopback-only bind validation, HTTP timeouts, and graceful shutdown.
- Unit/API tests and SQLite persistence tests.

P0 does **not** implement heartbeat processing, the lifecycle timeout scanner, a running Agent, config snapshot/rollout, metrics, or fault-injection experiments. Those remain P1–P3 work.

## Requirements

- Go 1.26.x
- SQLite driver: modernc.org/sqlite v1.64.0 (pure Go; CGO is not required by this driver)

## Configure and run

~~~bash
export ADMIN_TOKEN='replace-with-a-random-secret-at-least-32-characters'
export AGENT_TOKENS_JSON='{"edge-001":"replace-with-another-random-secret-at-least-32-characters"}'
export DATABASE_PATH='./data/control.db'
export HTTP_ADDR='127.0.0.1:8080'

go mod tidy
go test ./...
go run ./cmd/control
~~~

The service deliberately binds only to localhost or a loopback IP. Do not expose this local credential model on an untrusted network. A remote deployment requires TLS termination and a production-grade identity/secret lifecycle.

## Register a node

Generate one UUIDv4 registration_id for a process registration and reuse it for retries of that same operation. A new process uses a new registration ID.

~~~bash
REGISTRATION_ID='123e4567-e89b-42d3-a456-426614174000'
AGENT_TOKEN='replace-with-the-edge-001-token'

curl -sS http://127.0.0.1:8080/api/v1/nodes/register \
  -H "Authorization: Bearer $AGENT_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"node_id":"edge-001","region":"tw-central","isp":"example-isp","agent_version":"0.1.0","registration_id":"123e4567-e89b-42d3-a456-426614174000"}'
~~~

A first registration returns HTTP 201. An idempotent retry returns HTTP 200 with the original session ID. A new registration ID rotates the node session and resets its heartbeat sequence.

## Admin APIs

Admin APIs require ADMIN_TOKEN, which is distinct from all Agent credentials.

~~~bash
curl -sS 'http://127.0.0.1:8080/api/v1/nodes?region=tw-central&limit=50' \
  -H "Authorization: Bearer $ADMIN_TOKEN"

curl -sS http://127.0.0.1:8080/api/v1/nodes/edge-001 \
  -H "Authorization: Bearer $ADMIN_TOKEN"
~~~

| Method | Path | Auth | Purpose |
|---|---|---|---|
| POST | /api/v1/nodes/register | Node token | Idempotent registration and session issuance |
| GET | /api/v1/nodes/{node_id} | Admin token | Node detail |
| GET | /api/v1/nodes | Admin token | List with optional state/region filters and pagination |
| GET | /healthz | None | Process liveness |
| GET | /readyz | None | Database readiness |

## SQLite and concurrency boundaries

SQLite is an embedded local database, not a multi-writer distributed database. This phase uses a single pooled connection, foreign keys, WAL, a bounded busy timeout, and short transactions. Database calls receive request/task contexts. Do not place the database file on a shared network filesystem or infer multi-instance coordination from this implementation.

Registration, its idempotency record, and its audit event commit in one transaction. A failed/unknown commit result must be resolved by querying the registration ID rather than assuming the transaction did not commit.

## Verify

~~~bash
go test -count=1 ./...
go test -race -count=1 ./...
go build ./...
~~~

CI runs these checks using Go 1.26.x. The SQLite tests verify migration re-entry, durable idempotency across reopening the database, session rotation, registration ID conflicts, list filtering, and pagination.

## Next milestones

- **P1:** heartbeat endpoint, session/sequence validation, persisted lifecycle state transitions, and timeout scanner with CAS updates.
- **P2:** immutable config snapshots, rollout state machine, Agent pull/apply protocol, and application attempts.
- **P3:** metrics, structured logs, fault injection, and experiment report.
