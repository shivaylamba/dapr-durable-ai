"""Entry point: an HTTP server for health checks plus the workflow worker."""

from __future__ import annotations

import logging
import threading
import time
import urllib.request
from contextlib import asynccontextmanager

import dapr.ext.workflow as wf
import uvicorn
from dapr_agents import DurableAgent
from dapr_agents.agents.configs import AgentExecutionConfig, AgentMCPConfig, AgentMemoryConfig
from fastapi import FastAPI, Response

from . import llm, runs, workflow
from .config import settings
from .tools import run_context, search_knowledge

logging.basicConfig(level=logging.INFO, format='{"time":"%(asctime)s","level":"%(levelname)s","logger":"%(name)s","msg":"%(message)s","service":"agent"}')
log = logging.getLogger("agent")

_state = {"ready": False, "runtime": None}


def _wait_for_sidecar(timeout: float = 120.0) -> None:
    """Block until the sidecar can serve outbound calls.

    The outbound health endpoint turns healthy before the sidecar has finished
    waiting for this app, so the two never wait on each other.
    """
    deadline = time.monotonic() + timeout
    url = f"http://127.0.0.1:{settings.dapr_http_port}/v1.0/healthz/outbound"
    while time.monotonic() < deadline:
        try:
            with urllib.request.urlopen(url, timeout=2) as res:
                if res.status < 300:
                    return
        except OSError:
            pass
        time.sleep(1)
    raise RuntimeError("the Dapr sidecar did not become healthy in time")


def _start_worker() -> None:
    try:
        _wait_for_sidecar()
        runtime = wf.WorkflowRuntime()
        workflow.register(runtime)

        agent = DurableAgent(
            name=workflow.AGENT_NAME,
            role="Research analyst",
            goal="Answer questions from the user's own documents, with citations",
            instructions=workflow.INSTRUCTIONS,
            llm=llm.build(),
            tools=[search_knowledge],
            execution=AgentExecutionConfig(max_iterations=settings.max_iterations),
            # Cross-run memory is handled by ResearchWorkflow (see memory.py),
            # so the per-run summary call would be an extra model call for nothing.
            memory=AgentMemoryConfig(summarize_on_completion=False),
            mcp=AgentMCPConfig(enabled=False),
            tool_call_headers=run_context,
        )
        if agent.agent_workflow_name != workflow.AGENT_WORKFLOW:
            raise RuntimeError(f"agent workflow is {agent.agent_workflow_name}, expected {workflow.AGENT_WORKFLOW}")
        agent.register(runtime)

        runtime.start()
        _state["runtime"] = runtime
        _state["ready"] = True
        log.info("workflow worker started; llm provider=%s model=%s", settings.llm_provider, llm.model_name())
    except Exception:  # noqa: BLE001
        log.exception("worker failed to start")
        # Exit so Kubernetes restarts the pod instead of leaving it half-alive.
        import os

        os._exit(1)


@asynccontextmanager
async def lifespan(_: FastAPI):
    threading.Thread(target=_start_worker, name="workflow-bootstrap", daemon=True).start()
    yield
    runtime = _state.get("runtime")
    if runtime is not None:
        runtime.shutdown()


app = FastAPI(lifespan=lifespan, docs_url=None, redoc_url=None, openapi_url=None)


@app.get("/healthz")
def healthz() -> Response:
    return Response(status_code=204)


@app.get("/readyz")
def readyz() -> Response:
    if not _state["ready"]:
        return Response(status_code=503, content="workflow worker not started")
    try:
        runs.ping()
    except Exception:  # noqa: BLE001
        return Response(status_code=503, content="database unreachable")
    return Response(status_code=204)


def main() -> None:
    uvicorn.run(app, host="0.0.0.0", port=settings.port, log_level="warning", access_log=False)


if __name__ == "__main__":
    main()
