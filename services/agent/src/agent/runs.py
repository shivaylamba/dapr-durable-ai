"""Research run records in MongoDB.

The gateway creates a run; this service's workflow activities update it. Every
update is filtered by tenant, and none can move a run out of a final status.
"""

from __future__ import annotations

import re
from datetime import datetime, timezone
from typing import Any

from pymongo import MongoClient
from pymongo.collection import Collection

from .config import settings

TERMINAL = ["completed", "failed", "rejected", "expired", "cancelled"]

_client: MongoClient | None = None


def _runs() -> Collection:
    global _client
    if _client is None:
        _client = MongoClient(settings.mongodb_uri, appname="agent", serverSelectionTimeoutMS=10000)
    return _client[settings.mongodb_db]["research_runs"]


def ping() -> None:
    _runs().database.client.admin.command("ping")


def _now() -> datetime:
    return datetime.now(timezone.utc)


def _open(tenant_id: str, run_id: str) -> dict[str, Any]:
    return {"_id": run_id, "tenant_id": tenant_id, "status": {"$nin": TERMINAL}}


def get(run_id: str) -> dict[str, Any] | None:
    return _runs().find_one({"_id": run_id}, {"steps": 0})


def set_status(tenant_id: str, run_id: str, status: str, message: str, extra: dict[str, Any] | None = None) -> None:
    now = _now()
    fields: dict[str, Any] = {"status": status, "updated_at": now}
    fields.update(extra or {})
    _runs().update_one(
        _open(tenant_id, run_id),
        {"$set": fields, "$push": {"steps": {"at": now, "kind": status, "message": message}}},
    )


def add_step(tenant_id: str, run_id: str, kind: str, message: str) -> None:
    now = _now()
    _runs().update_one(
        _open(tenant_id, run_id),
        {"$set": {"updated_at": now}, "$push": {"steps": {"at": now, "kind": kind, "message": message}}},
    )


def add_evidence(tenant_id: str, run_id: str, hits: list[dict[str, Any]]) -> list[dict[str, Any]]:
    """Record retrieved chunks on the run and number them for citation.

    A chunk keeps the number it was first given, so the same passage found by
    two searches is cited once. Returns the hits with their numbers.
    """
    run = _runs().find_one({"_id": run_id, "tenant_id": tenant_id}, {"evidence": 1}) or {}
    evidence: list[dict[str, Any]] = list(run.get("evidence") or [])
    by_chunk = {e["chunk_id"]: e["n"] for e in evidence}
    numbered = []
    for h in hits:
        n = by_chunk.get(h["chunk_id"])
        if n is None:
            n = len(evidence) + 1
            by_chunk[h["chunk_id"]] = n
            evidence.append(
                {"n": n, "chunk_id": h["chunk_id"], "doc_id": h["doc_id"], "source": h.get("source", ""),
                 "snippet": (h.get("text") or "")[:280]}
            )
        numbered.append({**h, "n": n})
    _runs().update_one({"_id": run_id, "tenant_id": tenant_id}, {"$set": {"evidence": evidence, "updated_at": _now()}})
    return numbered


_CITE = re.compile(r"\[(\d{1,3})\]")


def cited(answer: str, evidence: list[dict[str, Any]]) -> list[dict[str, Any]]:
    """Return the evidence entries the answer actually cites, in number order."""
    used = {int(m) for m in _CITE.findall(answer or "")}
    return [e for e in sorted(evidence, key=lambda e: e["n"]) if e["n"] in used]


def complete(tenant_id: str, run_id: str, answer: str, model: str) -> dict[str, Any]:
    run = _runs().find_one({"_id": run_id, "tenant_id": tenant_id}, {"evidence": 1}) or {}
    citations = cited(answer, list(run.get("evidence") or []))
    set_status(tenant_id, run_id, "completed", "Answer ready",
               {"answer": answer, "citations": citations, "model": model})
    return {"citations": len(citations)}


def fail(tenant_id: str, run_id: str, reason: str) -> None:
    set_status(tenant_id, run_id, "failed", "The run failed", {"error": reason[:500]})
