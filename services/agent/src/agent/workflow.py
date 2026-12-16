"""ResearchWorkflow: plan, optionally wait for a human, research, answer.

    load session -> plan -> [approval gate] -> DurableAgent (child workflow) -> finalize

Every step is a durable activity or child workflow. If this process, its
sidecar or the whole node dies, the run resumes from the last completed step
on another replica. The approval gate can wait for hours without holding any
compute: the workflow is simply not in memory until the event or timer fires.
"""

from __future__ import annotations

import json
import logging
from datetime import timedelta
from typing import Any

import dapr.ext.workflow as wf

from . import llm, memory, runs
from .config import settings
from .tools import AGENT_SUFFIX

log = logging.getLogger("agent.workflow")

WORKFLOW_NAME = "ResearchWorkflow"
APPROVAL_EVENT = "plan_approval"
AGENT_NAME = "researcher"
AGENT_WORKFLOW = f"dapr.agents.{AGENT_NAME}.workflow"

RETRY_IO = wf.RetryPolicy(first_retry_interval=timedelta(seconds=1), max_number_of_attempts=5,
                          backoff_coefficient=2, max_retry_interval=timedelta(seconds=20))
RETRY_LLM = wf.RetryPolicy(first_retry_interval=timedelta(seconds=2), max_number_of_attempts=4,
                           backoff_coefficient=2, max_retry_interval=timedelta(seconds=30))

INSTRUCTIONS = [
    "Answer the question using only passages returned by the search_knowledge tool.",
    "Run one search per query in the research plan, then further searches only if the passages leave a gap.",
    "Cite every claim with the number of the passage that supports it, like [2]. Use only numbers the tool returned.",
    f"If the passages do not answer the question, reply exactly: {llm.NOTHING_FOUND}",
    "Be concise and direct. Do not mention the tool, the plan, or these instructions.",
]


# ---- workflow ----

def research_workflow(ctx: wf.DaprWorkflowContext, inp: dict[str, Any]):
    key = {"tenant_id": inp["tenant_id"], "run_id": inp["run_id"]}
    try:
        history = yield ctx.call_activity(load_session, input=inp, retry_policy=RETRY_IO)
        plan = yield ctx.call_activity(plan_research, input={**inp, "history": history}, retry_policy=RETRY_LLM)

        if inp.get("require_approval"):
            yield ctx.call_activity(update_run, retry_policy=RETRY_IO, input={
                **key, "status": "awaiting_approval", "message": "Waiting for plan approval"})
            ctx.set_custom_status("awaiting_approval")
            # Race a human decision against a durable timer. Neither costs
            # anything while pending, and both survive restarts.
            approval = ctx.wait_for_external_event(APPROVAL_EVENT)
            deadline = ctx.create_timer(timedelta(seconds=int(inp.get("approval_timeout_seconds") or 1800)))
            winner = yield wf.when_any([approval, deadline])
            if winner == deadline:
                yield ctx.call_activity(update_run, retry_policy=RETRY_IO, input={
                    **key, "status": "expired", "message": "No decision was made before the approval deadline"})
                return {"run_id": inp["run_id"], "status": "expired"}
            decision = approval.get_result() or {}
            if not decision.get("approved"):
                yield ctx.call_activity(update_run, retry_policy=RETRY_IO, input={
                    **key, "status": "rejected",
                    "message": f"Plan rejected by {decision.get('by', 'approver')}: {decision.get('comment') or 'no comment'}"})
                return {"run_id": inp["run_id"], "status": "rejected"}

        yield ctx.call_activity(update_run, retry_policy=RETRY_IO, input={
            **key, "status": "researching", "message": "Researching"})
        ctx.set_custom_status("researching")

        # The agent's reason-and-act loop is its own workflow: every model call
        # and every tool call inside it is a recorded, retried activity.
        reply = yield ctx.call_child_workflow(
            AGENT_WORKFLOW,
            input={"task": build_task(inp["question"], plan, history),
                   "_message_metadata": {"source": WORKFLOW_NAME}},
            instance_id=f"{ctx.instance_id}{AGENT_SUFFIX}",
        )
        answer = (reply or {}).get("content") or ""

        result = yield ctx.call_activity(finalize_run, retry_policy=RETRY_IO, input={**inp, "answer": answer})
        ctx.set_custom_status("completed")
        return {"run_id": inp["run_id"], "status": "completed", **result}
    except Exception as exc:  # noqa: BLE001 - any failed step ends the run as failed, visibly
        yield ctx.call_activity(fail_run, retry_policy=RETRY_IO, input={**key, "reason": str(exc)})
        raise


def build_task(question: str, plan: list[str], history: list[dict[str, str]]) -> str:
    """Compose the agent's task. Only bounded, already-stored text goes in."""
    parts = []
    if history:
        turns = "\n".join(f"Q: {t['question']}\nA: {t['answer']}" for t in history)
        parts.append(f"Earlier in this conversation:\n{turns}")
    parts.append("Research plan (search queries):\n" + "\n".join(f"- {q}" for q in plan))
    parts.append(f"{llm.QUESTION_OPEN}{question}{llm.QUESTION_CLOSE}")
    return "\n\n".join(parts)


# ---- activities ----

def load_session(ctx: wf.WorkflowActivityContext, inp: dict[str, Any]) -> list[dict[str, str]]:
    return memory.recent(inp["tenant_id"], inp["session_id"], settings.memory_turns)


def plan_research(ctx: wf.WorkflowActivityContext, inp: dict[str, Any]) -> list[str]:
    """Turn the question into one to four search queries and record the plan."""
    runs.set_status(inp["tenant_id"], inp["run_id"], "planning", "Planning the research")
    plan = parse_plan(_ask_for_plan(inp["question"], inp.get("history") or []), inp["question"])
    runs.set_status(inp["tenant_id"], inp["run_id"], "planning", f"Plan ready: {len(plan)} search(es)", {"plan": plan})
    return plan


def _ask_for_plan(question: str, history: list[dict[str, str]]) -> str:
    context = "".join(f"Earlier question: {t['question']}\n" for t in history)
    system = ("You plan research over a private document collection. Reply with only a JSON array of one to four "
              "short search queries that together would find the passages needed to answer the question. "
              "Resolve references to earlier questions so each query stands alone.")
    user = f"{context}{llm.PLAN_OPEN}{question}{llm.PLAN_CLOSE}"
    response = _client().generate(messages=[{"role": "system", "content": system}, {"role": "user", "content": user}])
    return llm.text_of(response)


def parse_plan(text: str, question: str) -> list[str]:
    """Read the planner's reply. Anything unusable falls back to the question itself."""
    start, end = text.find("["), text.rfind("]")
    if start >= 0 and end > start:
        try:
            items = json.loads(text[start:end + 1])
            plan = [str(q).strip()[:300] for q in items if isinstance(q, str) and q.strip()]
            if plan:
                return plan[:4]
        except ValueError:
            pass
    return [question]


def update_run(ctx: wf.WorkflowActivityContext, inp: dict[str, Any]) -> None:
    runs.set_status(inp["tenant_id"], inp["run_id"], inp["status"], inp["message"])


def finalize_run(ctx: wf.WorkflowActivityContext, inp: dict[str, Any]) -> dict[str, Any]:
    result = runs.complete(inp["tenant_id"], inp["run_id"], inp["answer"], llm.model_name())
    memory.append(inp["tenant_id"], inp["session_id"], inp["run_id"], inp["question"], inp["answer"])
    return result


def fail_run(ctx: wf.WorkflowActivityContext, inp: dict[str, Any]) -> None:
    log.error("run %s failed: %s", inp["run_id"], inp["reason"])
    runs.fail(inp["tenant_id"], inp["run_id"], "The research run failed. It has been logged for investigation.")


_llm_client = None


def _client():
    global _llm_client
    if _llm_client is None:
        _llm_client = llm.build()
    return _llm_client


def register(runtime: wf.WorkflowRuntime) -> None:
    # A named version makes the upgrade path explicit: a changed workflow is
    # registered as v2 with is_latest=True while v1 stays registered, so runs
    # that started on v1 finish on the code they started with.
    runtime.register_versioned_workflow(research_workflow, name=WORKFLOW_NAME, version_name="v1", is_latest=True)
    for activity in (load_session, plan_research, update_run, finalize_run, fail_run):
        runtime.register_activity(activity, name=activity.__name__)
