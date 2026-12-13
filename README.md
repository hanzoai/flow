# Flow — the Hanzo Factory canvas

Build an agent workflow on a visual canvas, run it, read what it did.

- **web/** — the canvas at [factory.hanzo.ai/flow](https://factory.hanzo.ai/flow): a static
  React app built by [hanzoai/spa](https://github.com/hanzoai/spa), signed in
  through Hanzo IAM, talking to `/v1/flow` on the same origin.
- **core/** — the Go scheduler (`github.com/hanzoai/flow/core`): a step DAG
  with approvals, durable and in-process modes. Hanzo Cloud's Studio imports it.

The engine that runs a workflow is Hanzo Cloud's `apps/flow`
([hanzoai/cloud](https://github.com/hanzoai/cloud)). A workflow is a
`hanzo.flow/v1` document: nodes of kind `trigger`, `set`, `branch`, `agent`,
`mcp`, `http`, `media`, `wait`, `output`, joined by edges. Every call carries
the caller's IAM bearer; the org comes from the token and nothing else.

```
POST   /v1/flow/workflows          create
GET    /v1/flow/workflows          list
GET    /v1/flow/workflows/{id}     read
PATCH  /v1/flow/workflows/{id}     update, lock
DELETE /v1/flow/workflows/{id}     delete
POST   /v1/flow/runs               run
GET    /v1/flow/runs?workflow={id} run history
GET    /v1/flow/status             engine
```

## Develop

```
cd web && pnpm install && pnpm dev      # http://localhost:3000, API at api.hanzo.ai
cd core && go test ./...
```

`hanzo.yml` runs both test lanes on every push and publishes `web/dist` to the
Sites plane as project `flow` on main.

## License

MIT, see [LICENSE](LICENSE).
