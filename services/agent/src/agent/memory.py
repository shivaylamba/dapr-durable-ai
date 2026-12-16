"""Per-session conversation memory, stored through the Dapr state API.

Dapr Agents 1.3 rebuilds a conversation from workflow history within one run,
but does not carry it across runs. Multi-turn sessions are therefore kept here:
each completed run appends one turn, and the next run in the same session gets
the most recent turns as context.
"""

from __future__ import annotations

from datetime import datetime, timezone
from typing import Any

from . import sidecar

MAX_TURNS_KEPT = 20
MAX_CHARS = 1500


def _key(tenant_id: str, session_id: str) -> str:
    # The tenant is part of the key, so one tenant can never read another's
    # session even if it guesses the session ID.
    return f"session:{tenant_id}:{session_id}"


def recent(tenant_id: str, session_id: str, turns: int) -> list[dict[str, str]]:
    value, _ = sidecar.get_state(_key(tenant_id, session_id))
    history = (value or {}).get("turns", [])
    return [{"question": t["question"], "answer": t["answer"]} for t in history[-turns:]]


def append(tenant_id: str, session_id: str, run_id: str, question: str, answer: str) -> None:
    """Append a turn. Idempotent per run, and safe against concurrent runs."""
    key = _key(tenant_id, session_id)
    for _ in range(5):
        value, etag = sidecar.get_state(key)
        turns: list[dict[str, Any]] = list((value or {}).get("turns", []))
        if any(t.get("run_id") == run_id for t in turns):
            return  # this activity already ran once
        turns.append({"run_id": run_id, "question": question[:MAX_CHARS], "answer": answer[:MAX_CHARS],
                      "at": datetime.now(timezone.utc).isoformat()})
        try:
            sidecar.save_state(key, {"turns": turns[-MAX_TURNS_KEPT:]}, etag)
            return
        except sidecar.SidecarError as e:
            if e.status not in (409, 412):
                raise
    raise RuntimeError("could not append to session memory after repeated write conflicts")
