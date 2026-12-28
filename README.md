# demo

A public demo page. It shows its version, its environment and a visit count that lives in
Postgres. It has no forms, sets no cookies and does not log client addresses.

It is the first public app on the homelab app deployment path: a Go web app with one
Postgres database, released by a merge here and deployed through a signed GitOps gate.

## What it needs

`score.yaml` says what the app is and needs. Nothing in it depends on the environment.

| Score resource | Platform object | Gives the app |
|---|---|---|
| `db` (postgres) | `PostgresInstance demo-db` | `DATABASE_URL` |
| `route` (route) | `HTTPRoute demo-route` | the HTTP route, host `demo.invalid` here |

The deploy repo sets the real hostnames, `APP_ENV`, `PUBLIC_BASE_URL`, the replicas and the
database plan for each environment.

## Settings

| Variable | Default | Meaning |
|---|---|---|
| `DATABASE_URL` | (required) | Postgres connection URI |
| `APP_ENV` | `development` | Environment name shown on the page |
| `PUBLIC_BASE_URL` | empty | Canonical URL of the page |
| `FLUSH_INTERVAL` | `10s` | Time between two writes of the visit count |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error` |
| `PORT` | `8080` | Listen port |

The version comes from the build: `docker build --build-arg VERSION=<version>`. The release
CI passes the release version.

## Endpoints

| Path | What it does |
|---|---|
| `GET /` | The page. Each GET counts one visit. A HEAD does not |
| `GET /style.css` | The style sheet |
| `GET /healthz` | Liveness: the process serves HTTP. It does not check the database |
| `GET /readyz` | Readiness: the migrations are done and the database answers. Monitors use this path, so they do not add visits |

Each other path gives `404`. Each other method on these paths gives `405`.

## The visit count

Each pod counts visits in memory and adds them to the one row of `visits` once per
`FLUSH_INTERVAL`, in one `UPDATE`. So the database gets at most one write per pod per
interval, whatever the traffic. With no new visits, the pod only reads the total. A pod
also writes its last visits when it stops. A failed write keeps the visits for the next one.

## Database migrations

The app runs its migrations itself when it starts:

- The SQL files are in `migrations/`, named `NNNN_name.sql`, and embedded in the binary.
- Before it migrates, the app takes the Postgres advisory lock **`1684368751`** (the bytes
  of `demo` as a big-endian integer). Two replicas never migrate at the same time. Do not
  change this key.
- Each migration runs in its own transaction and adds its row to `schema_migrations`.
- The HTTP server starts at once. `/readyz` fails until the migrations are done, and the
  app retries them with a backoff while the database starts.

Every migration must be **backward compatible**, because the old version runs against the
new schema during a rollout and after a rollback: expand, then migrate, then contract in a
later release.

## Develop

```sh
docker run -d --name demo-pg -e POSTGRES_PASSWORD=pw -p 5432:5432 postgres:17-alpine
DATABASE_URL='postgres://postgres:pw@localhost:5432/postgres?sslmode=disable' go run .
go test ./...
```
