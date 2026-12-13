# Flow — the Hanzo Factory canvas

Two things live here, and only two:

- `web/` — the Flow canvas, a static single-page app. Built by `spa build` (hanzo.ai/spa v1.4.13+)
  (hanzoai/spa, a Go binary embedding esbuild; no Vite, no Node build tooling).
  React 19, `@hanzo/gui` + `@hanzo/ui` + `@hanzo/design`, `@xyflow/react` for
  the canvas, `@hanzo/iam` for sign-in. Published by `hanzo.yml`'s `site:` lane
  as project `flow` (namespace hanzoai) and served at factory.hanzo.ai/flow (built with base /flow into flow/), where the
  ingress sends `/v1` and `/.well-known` to cloud (hanzo-inc/universe
  `infra/sites/sites.yaml`, entry `flow-hanzo-ai`).
- `core/` — `github.com/hanzoai/flow/core`, the Go step scheduler (topological
  order, approvals, durable/in-process modes). Imported by hanzoai/cloud
  `apps/studio`. Tested by the `core` lane.

## Where the engine is

Not here. A workflow runs in Hanzo Cloud `apps/flow` (`/v1/flow`): workflows
are stored per org, only `hanzo.flow/v1` documents are accepted, runs execute
in cloud's Go DAG executor, approvals bind to the workflow version. The Python
backend (FastAPI, Langflow lineage), its builder UI, the `flowweb` front door,
the Docker lane and the `flow` Deployment are deleted; do not bring any back.

## Auth

IAM client `hanzo-git`, Factory's own (universe `iam-provision.yaml`), with a PKCE
code and no secret, returning to `https://factory.hanzo.ai/flow/callback`
for `pnpm dev`). The SDK does PKCE against api.hanzo.ai and exchanges tokens at
this origin's `/v1/iam`, so no request leaves the origin. The org is the
token's; the UI never sends one.

## Graph document

`{"schema":"hanzo.flow/v1","nodes":[{id,type,data}],"edges":[{source,target,branch?}]}`.
Kinds and the `data` keys the engine reads: trigger(payload, defaults),
set(assignments), branch(condition{left,operator,right} | expression),
agent(prompt, system, model, temperature, max_tokens, response_format),
mcp(tool, endpoint, args), http(url, method, headers, body),
media(prompt, model, mode, size), wait(seconds), output(template | fields).
Canvas layout rides in `data.position`. Limits 256 nodes / 1024 edges; an empty
graph cannot run (400).

## Run

```
cd web && pnpm install && pnpm typecheck && pnpm test && pnpm build
cd core && go vet ./... && go test ./...
```
