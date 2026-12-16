"""Tools the research agent can call."""

from __future__ import annotations

import json

from dapr_agents import tool
from dapr_agents.tool import get_tool_call_headers
from dapr_agents.types.workflow import WorkflowRunStart
from pydantic import BaseModel, Field

from . import runs, sidecar
from .config import settings

AGENT_SUFFIX = "_agent"


class SearchArgs(BaseModel):
    query: str = Field(description="A focused search query, phrased the way the answer would be written.")


def run_context(start: WorkflowRunStart) -> dict[str, str]:
    """Derive the trusted context for a tool call from the workflow it runs in.

    The model chooses a tool's arguments, so nothing that decides *whose* data
    is searched may be an argument. The tenant comes from the run record, which
    the gateway wrote from a verified token; the run is identified by the agent
    workflow's instance ID, which the parent workflow sets and the model never
    sees. Dapr Agents calls this inside the tool activity and exposes the
    result to the tool as per-call headers.
    """
    run_id = start.instance_id.removesuffix(AGENT_SUFFIX)
    run = runs.get(run_id)
    if not run:
        raise RuntimeError(f"no run record for workflow instance {start.instance_id}")
    return {"x-run-id": run_id, "x-tenant-id": run["tenant_id"]}


@tool(args_model=SearchArgs)
def search_knowledge(query: str) -> str:
    """Search the user's uploaded documents and return the most relevant passages.

    Each passage has a number `n`. Cite a passage in the answer as [n].
    """
    ctx = get_tool_call_headers()
    run_id, tenant_id = ctx.get("x-run-id"), ctx.get("x-tenant-id")
    if not run_id or not tenant_id:
        raise RuntimeError("search_knowledge was called outside a research run")

    result = sidecar.search(tenant_id, query, settings.search_top_n)
    numbered = runs.add_evidence(tenant_id, run_id, result.get("hits", []))
    runs.add_step(tenant_id, run_id, "search", f"Searched: {query[:200]} ({len(numbered)} passages)")
    return json.dumps({"results": [{"n": h["n"], "source": h.get("source", ""), "text": h["text"]} for h in numbered]})
