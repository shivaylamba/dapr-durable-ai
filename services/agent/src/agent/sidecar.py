"""Calls to this app's Dapr sidecar over its HTTP API.

Two building blocks are used here: service invocation (to reach the knowledge
app with mTLS, access control and resiliency applied by Dapr) and state
management (conversation memory, with ETags for optimistic concurrency).
"""

from __future__ import annotations

import json
import urllib.error
import urllib.request
from typing import Any

from .config import settings


class SidecarError(RuntimeError):
    def __init__(self, status: int, body: str):
        super().__init__(f"dapr sidecar returned HTTP {status}: {body[:200]}")
        self.status = status


def _call(method: str, path: str, body: Any | None = None, headers: dict[str, str] | None = None,
          timeout: float = 30.0) -> tuple[int, dict[str, str], bytes]:
    data = None if body is None else json.dumps(body).encode()
    req = urllib.request.Request(f"http://127.0.0.1:{settings.dapr_http_port}{path}", data=data, method=method)
    req.add_header("Content-Type", "application/json")
    if settings.dapr_api_token:
        req.add_header("dapr-api-token", settings.dapr_api_token)
    for k, v in (headers or {}).items():
        req.add_header(k, v)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as res:
            return res.status, dict(res.headers), res.read()
    except urllib.error.HTTPError as e:
        raise SidecarError(e.code, e.read().decode(errors="replace")) from e


def search(tenant_id: str, query: str, top_n: int) -> dict[str, Any]:
    """Search the tenant's knowledge through the knowledge app."""
    _, _, raw = _call("POST", f"/v1.0/invoke/{settings.knowledge_app_id}/method/search",
                      {"tenant_id": tenant_id, "query": query, "top_n": top_n})
    return json.loads(raw)


def get_state(key: str) -> tuple[Any | None, str | None]:
    status, headers, raw = _call("GET", f"/v1.0/state/{settings.memory_store}/{key}")
    if status == 204 or not raw:
        return None, None
    return json.loads(raw), headers.get("ETag") or headers.get("Etag")


def save_state(key: str, value: Any, etag: str | None) -> None:
    """Save with first-write-wins: a concurrent writer makes this raise (HTTP 409)."""
    item: dict[str, Any] = {"key": key, "value": value, "options": {"concurrency": "first-write"}}
    if etag:
        item["etag"] = etag
    _call("POST", f"/v1.0/state/{settings.memory_store}", [item])
