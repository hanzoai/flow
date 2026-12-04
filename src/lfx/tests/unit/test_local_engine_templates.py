import json
import threading
from copy import deepcopy
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from typing import Any

import pytest
from lfx.base.models.hanzo_constants import DEFAULT_HANZO_BASE_URL, hanzo_base_url
from lfx.components.hanzo.hanzo_ai import (
    HANZO_DEFAULT_BASE_URL,
    HANZO_LOCAL_ENGINE_API_KEY,
    HanzoAIModelComponent,
)
from lfx.graph import Graph
from openai import OpenAIError
from typing_extensions import Self

REPO_ROOT = Path(__file__).resolve().parents[4]
STARTER_DIR = REPO_ROOT / "src" / "backend" / "base" / "flow" / "initial_setup" / "starter_projects"
EXPECTED_TEMPLATES = (
    "Local Engine RAG.json",
    "Local Engine Router.json",
    "Local Engine Tool Agent.json",
)
LOCAL_ENGINE_BASE_URL = "http://127.0.0.1:1234/v1"


def _to_sse_chunks(body: dict[str, Any]) -> bytes:
    choice = body["choices"][0]
    message = choice["message"]
    finish_reason = choice.get("finish_reason", "stop")
    model = body.get("model", "zen5")
    chunks: list[dict[str, Any]] = []
    if message.get("tool_calls"):
        delta_calls = []
        for idx, tc in enumerate(message["tool_calls"]):
            delta_calls.append(
                {
                    "index": idx,
                    "id": tc["id"],
                    "type": tc["type"],
                    "function": tc["function"],
                }
            )
        chunks.append(
            {
                "id": body["id"],
                "object": "chat.completion.chunk",
                "created": body["created"],
                "model": model,
                "choices": [
                    {
                        "index": 0,
                        "delta": {"role": "assistant", "tool_calls": delta_calls},
                        "finish_reason": None,
                    }
                ],
            }
        )
    else:
        chunks.append(
            {
                "id": body["id"],
                "object": "chat.completion.chunk",
                "created": body["created"],
                "model": model,
                "choices": [
                    {
                        "index": 0,
                        "delta": {"role": "assistant", "content": message.get("content", "")},
                        "finish_reason": None,
                    }
                ],
            }
        )
    chunks.append(
        {
            "id": body["id"],
            "object": "chat.completion.chunk",
            "created": body["created"],
            "model": model,
            "choices": [{"index": 0, "delta": {}, "finish_reason": finish_reason}],
            "usage": body.get("usage"),
        }
    )
    lines = [f"data: {json.dumps(chunk)}\n\n" for chunk in chunks]
    lines.append("data: [DONE]\n\n")
    return "".join(lines).encode("utf-8")


class _MockHanzoEngineServer:
    def __init__(self, handler_fn):
        self.requests: list[dict[str, Any]] = []
        server_ref = self

        class _Handler(BaseHTTPRequestHandler):
            def log_message(self, *_args: object) -> None:
                return

            def do_POST(self) -> None:
                length = int(self.headers.get("Content-Length", "0"))
                raw = self.rfile.read(length).decode("utf-8")
                payload = json.loads(raw)
                server_ref.requests.append(payload)
                body = handler_fn(payload, len(server_ref.requests))
                if payload.get("stream"):
                    encoded = _to_sse_chunks(body)
                    content_type = "text/event-stream"
                else:
                    encoded = json.dumps(body).encode("utf-8")
                    content_type = "application/json"
                self.send_response(200)
                self.send_header("Content-Type", content_type)
                self.send_header("Content-Length", str(len(encoded)))
                self.end_headers()
                self.wfile.write(encoded)

        self._httpd = ThreadingHTTPServer(("127.0.0.1", 0), _Handler)
        self._thread = threading.Thread(target=self._httpd.serve_forever, daemon=True)

    @property
    def base_url(self) -> str:
        host, port = self._httpd.server_address
        return f"http://{host}:{port}/v1"

    def __enter__(self) -> Self:
        self._thread.start()
        return self

    def __exit__(self, *_args: object) -> None:
        self._httpd.shutdown()
        self._httpd.server_close()
        self._thread.join(timeout=5)


def _chat_completion(content: str, model: str = "zen5", tool_calls: list[dict[str, Any]] | None = None) -> dict:
    message: dict[str, Any] = {"role": "assistant", "content": content}
    finish_reason = "stop"
    if tool_calls:
        message["content"] = None
        message["tool_calls"] = tool_calls
        finish_reason = "tool_calls"
    return {
        "id": "chatcmpl-local-engine",
        "object": "chat.completion",
        "created": 1700000000,
        "model": model,
        "choices": [{"index": 0, "message": message, "finish_reason": finish_reason}],
        "usage": {"prompt_tokens": 12, "completion_tokens": 8, "total_tokens": 20},
    }


def _load_template(filename: str) -> dict[str, Any]:
    return json.loads((STARTER_DIR / filename).read_text(encoding="utf-8"))


def _with_engine_url(payload: dict[str, Any], base_url: str) -> dict[str, Any]:
    updated = deepcopy(payload)
    for node in updated["data"]["nodes"]:
        template = node.get("data", {}).get("node", {}).get("template", {})
        if node.get("data", {}).get("type") == "HanzoAIModel" and "base_url" in template:
            template["base_url"]["value"] = base_url
    return updated


def _extract_output_texts(run_outputs: list[Any]) -> list[str]:
    texts: list[str] = []
    for run in run_outputs:
        for result in getattr(run, "outputs", []):
            results = getattr(result, "results", {})
            for value in results.values():
                text = getattr(value, "text", None)
                if text is not None:
                    texts.append(str(text))
    return texts


def test_hanzo_ai_model_local_loopback_does_not_require_api_key(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.delenv("HANZO_API_KEY", raising=False)
    monkeypatch.delenv("OPENAI_API_KEY", raising=False)
    monkeypatch.delenv("HANZO_BASE_URL", raising=False)
    monkeypatch.delenv("HANZO_AI_BASE_URL", raising=False)

    component = HanzoAIModelComponent(base_url=LOCAL_ENGINE_BASE_URL, model_name="zen5")
    model = component.build_model()

    assert model.openai_api_base == LOCAL_ENGINE_BASE_URL
    assert model.openai_api_key.get_secret_value() == HANZO_LOCAL_ENGINE_API_KEY


def test_hanzo_ai_model_honors_env_base_url_for_local_engine(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.delenv("HANZO_API_KEY", raising=False)
    monkeypatch.delenv("OPENAI_API_KEY", raising=False)
    monkeypatch.setenv("HANZO_BASE_URL", "http://localhost:1234/v1")

    component = HanzoAIModelComponent(base_url=HANZO_DEFAULT_BASE_URL, model_name="zen5-flash")
    model = component.build_model()

    assert model.openai_api_base == "http://localhost:1234/v1"
    assert model.openai_api_key.get_secret_value() == HANZO_LOCAL_ENGINE_API_KEY
    assert hanzo_base_url() == "http://localhost:1234/v1"


def test_hanzo_ai_model_remote_still_requires_api_key(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.delenv("HANZO_API_KEY", raising=False)
    monkeypatch.delenv("OPENAI_API_KEY", raising=False)
    monkeypatch.delenv("HANZO_BASE_URL", raising=False)
    monkeypatch.delenv("HANZO_AI_BASE_URL", raising=False)

    component = HanzoAIModelComponent(base_url=DEFAULT_HANZO_BASE_URL, model_name="zen5")
    with pytest.raises(OpenAIError):
        component.build_model()


@pytest.mark.parametrize("filename", EXPECTED_TEMPLATES)
def test_local_engine_starter_template_schema(filename: str) -> None:
    path = STARTER_DIR / filename
    assert path.is_file(), f"Missing starter template: {path}"
    payload = _load_template(filename)

    assert isinstance(payload["name"], str)
    assert payload["name"]
    assert isinstance(payload["description"], str)
    assert payload["description"]
    assert payload["is_component"] is False
    assert isinstance(payload["tags"], list)
    assert "local-engine" in payload["tags"]
    assert isinstance(payload["id"], str)
    assert payload["id"]

    nodes = payload["data"]["nodes"]
    edges = payload["data"]["edges"]
    node_ids = [node["id"] for node in nodes]
    assert len(node_ids) == len(set(node_ids))

    hanzo_nodes = [n for n in nodes if n["data"]["type"] == "HanzoAIModel"]
    assert hanzo_nodes
    for node in hanzo_nodes:
        assert node["data"]["node"]["template"]["base_url"]["value"] == LOCAL_ENGINE_BASE_URL

    node_id_set = set(node_ids)
    for edge in edges:
        assert edge["source"] in node_id_set
        assert edge["target"] in node_id_set

    graph = Graph.from_payload(payload)
    assert len(graph.vertices) == len(nodes)


async def test_local_engine_rag_template_executes_end_to_end(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.delenv("HANZO_API_KEY", raising=False)
    monkeypatch.delenv("OPENAI_API_KEY", raising=False)

    def handle(payload: dict[str, Any], _call_num: int) -> dict[str, Any]:
        joined = " ".join(str(m.get("content", "")) for m in payload["messages"])
        assert "127.0.0.1:1234/v1" in joined
        assert "Which port" in joined
        return _chat_completion("Hanzo Engine listens on http://127.0.0.1:1234/v1.", model=payload["model"])

    with _MockHanzoEngineServer(handle) as server:
        template = _with_engine_url(_load_template("Local Engine RAG.json"), server.base_url)
        graph = Graph.from_payload(template)
        outputs = await graph.arun(inputs=[{"input_value": "Which port does Hanzo Engine use?"}], types=["chat"])

    texts = _extract_output_texts(outputs)
    assert any("127.0.0.1:1234/v1" in text for text in texts)
    assert len(server.requests) == 1
    assert server.requests[0]["model"] == "zen5"


@pytest.mark.parametrize(
    ("route_label", "expected_model", "expected_reply"),
    [
        ("TECHNICAL", "zen5-coder", "Run go test ./... to verify the build."),
        ("GENERAL", "zen5", "Hanzo Flow lets you compose local AI workflows visually."),
    ],
)
async def test_local_engine_router_template_executes_both_branches(
    monkeypatch: pytest.MonkeyPatch,
    route_label: str,
    expected_model: str,
    expected_reply: str,
) -> None:
    monkeypatch.delenv("HANZO_API_KEY", raising=False)
    monkeypatch.delenv("OPENAI_API_KEY", raising=False)

    def handle(payload: dict[str, Any], call_num: int) -> dict[str, Any]:
        if call_num == 1:
            return _chat_completion(route_label, model=payload["model"])
        return _chat_completion(expected_reply, model=payload["model"])

    with _MockHanzoEngineServer(handle) as server:
        template = _with_engine_url(_load_template("Local Engine Router.json"), server.base_url)
        graph = Graph.from_payload(template)
        outputs = await graph.arun(inputs=[{"input_value": "Help me with my workflow"}], types=["chat"])

    texts = _extract_output_texts(outputs)
    assert any(expected_reply in text for text in texts)
    assert len(server.requests) == 2
    assert server.requests[0]["model"] == "zen5-flash"
    assert server.requests[1]["model"] == expected_model


async def test_local_engine_tool_agent_template_executes_calculator_tool(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.delenv("HANZO_API_KEY", raising=False)
    monkeypatch.delenv("OPENAI_API_KEY", raising=False)

    def handle(payload: dict[str, Any], call_num: int) -> dict[str, Any]:
        if call_num == 1:
            tools = payload.get("tools", [])
            assert tools, "Expected calculator tool to be bound to local engine request"
            tool_name = tools[0]["function"]["name"]
            return _chat_completion(
                "",
                model=payload["model"],
                tool_calls=[
                    {
                        "id": "call_calc_1",
                        "type": "function",
                        "function": {"name": tool_name, "arguments": json.dumps({"expression": "6 * 7"})},
                    }
                ],
            )
        tool_messages = [m for m in payload["messages"] if m.get("role") == "tool"]
        assert tool_messages
        assert "42" in str(tool_messages[-1].get("content", ""))
        return _chat_completion("The result of 6 * 7 is 42.", model=payload["model"])

    with _MockHanzoEngineServer(handle) as server:
        template = _with_engine_url(_load_template("Local Engine Tool Agent.json"), server.base_url)
        graph = Graph.from_payload(template)
        outputs = await graph.arun(inputs=[{"input_value": "What is 6 * 7?"}], types=["chat"])

    texts = _extract_output_texts(outputs)
    assert any("42" in text for text in texts)
    assert len(server.requests) == 2
