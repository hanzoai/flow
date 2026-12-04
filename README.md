<!-- markdownlint-disable MD030 -->

# Hanzo Flow

[![Open in Hanzo](https://hanzo.app/badges/open-in-hanzo.svg)](https://hanzo.app/dev/open?repo=github.com/hanzoai/flow&ref=main&action=open) [![Edit with Hanzo](https://hanzo.app/badges/edit-with-hanzo.svg)](https://hanzo.app/dev/open?repo=github.com/hanzoai/flow&ref=main&action=edit) [![Deploy with Hanzo](https://hanzo.app/badges/deploy-with-hanzo.svg)](https://hanzo.app/dev/open?repo=github.com/hanzoai/flow&ref=main&action=deploy)

[![Release Notes](https://img.shields.io/github/release/hanzoai/flow?style=flat-square)](https://github.com/hanzoai/flow/releases)
[![PyPI - License](https://img.shields.io/badge/license-MIT-orange)](https://opensource.org/licenses/MIT)
[![PyPI - Downloads](https://img.shields.io/pypi/dm/hanzoflow?style=flat-square)](https://pypistats.org/packages/hanzoflow)

**Hanzo Flow** is a powerful platform for building and deploying AI-powered agents and workflows. It provides developers with both a visual authoring experience and built-in API and MCP servers that turn every workflow into a tool that can be integrated into applications built on any framework or stack. Hanzo Flow comes with batteries included and supports all major LLMs, vector databases and a growing library of AI tools.

## Highlight features

- **Visual builder interface** to quickly get started and iterate.
- **Source code access** lets you customize any component using Python.
- **Interactive playground** to immediately test and refine your flows with step-by-step control.
- **Multi-agent orchestration** with conversation management and retrieval.
- **Deploy as an API** or export as JSON for Python apps.
- **Deploy as an MCP server** and turn your flows into tools for MCP clients.
- **Observability** with LangSmith, LangFuse and other integrations.
- **Enterprise-ready** security and scalability.

## Quickstart

### Install locally (recommended)

Requires Python 3.12–3.13 (matching `pyproject.toml`) and [uv](https://docs.astral.sh/uv/getting-started/installation/) (recommended package manager).

#### Install

From a fresh directory, run:
```shell
uv pip install hanzo-flow -U
```

#### Run

To start Hanzo Flow, run:
```shell
uv run flow run
```

Hanzo Flow starts at http://127.0.0.1:7860.

### Local `hanzoai/engine` starter workflows

To run against a local `hanzoai/engine` OpenAI-compatible server (`http://127.0.0.1:1234/v1`) without cloud API keys, set `HANZO_BASE_URL=http://127.0.0.1:1234/v1` (loopback endpoints do not require `HANZO_API_KEY`) and load one of the bundled starter templates in `src/backend/base/flow/initial_setup/starter_projects/`:

- `Local Engine RAG.json`
- `Local Engine Router.json`
- `Local Engine Tool Agent.json`

Validate templates locally with:
```shell
uv run lfx validate "src/backend/base/flow/initial_setup/starter_projects/Local Engine RAG.json" \
  "src/backend/base/flow/initial_setup/starter_projects/Local Engine Router.json" \
  "src/backend/base/flow/initial_setup/starter_projects/Local Engine Tool Agent.json"
```

## Other install options

### Run from source
If you've cloned this repository and want to contribute, run this command from the repository root:
```shell
make run_cli
```
For more information, see [DEVELOPMENT.md](./DEVELOPMENT.md).

### Docker
Start a Hanzo Flow container with default settings:
```shell
docker run -p 7860:7860 hanzoai/flow:latest
```
Hanzo Flow is available at http://localhost:7860/.

## Deployment

Hanzo Flow is completely open source and you can deploy it to all major deployment clouds.

## SDKs

Native SDKs for the canonical `/v1/flow/*` API (`https://api.hanzo.ai`) and embedded `flow-core` DAG engines:

- **Python**: [`src/sdk`](./src/sdk/README.md) (`hanzo-flow-sdk`)
- **Go**: [`sdk/go`](./sdk/go/README.md) (`github.com/hanzoai/flow/sdk/go`, zero external deps)
- **Rust**: [`sdk/rust`](./sdk/rust/README.md) (`hanzo-flow-sdk`)
- **C++20**: [`sdk/cpp`](./sdk/cpp/README.md) (`hanzo::flow` core DAG + `libcurl` REST client)

See [`sdk/README.md`](./sdk/README.md) for the full API surface and examples.

## Contribute

We welcome contributions from developers of all levels. If you'd like to contribute, please check our [contributing guidelines](./CONTRIBUTING.md) and help make Hanzo Flow more accessible.

