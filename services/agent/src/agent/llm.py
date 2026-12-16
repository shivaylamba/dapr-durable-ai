"""LLM providers.

Production uses Claude, either through the Dapr Conversation API (so the model
and its key are a Dapr component, swappable without a code change) or through
the Anthropic API directly. Development and CI use LocalChatClient, which needs
no key and always answers the same way for the same input.
"""

from __future__ import annotations

import json
import re
import uuid
from pathlib import Path
from typing import Any

from dapr_agents.llm.chat import ChatClientBase
from dapr_agents.types.message import (
    AssistantMessage,
    FunctionCall,
    LLMChatCandidate,
    LLMChatResponse,
    ToolCall,
)

from .config import settings

PLAN_OPEN, PLAN_CLOSE = "<plan_request>", "</plan_request>"
QUESTION_OPEN, QUESTION_CLOSE = "<question>", "</question>"
SEARCH_TOOL = "search_knowledge"
NOTHING_FOUND = "I could not find anything in your documents that answers this question."

_WORD = re.compile(r"[a-z0-9]+")
_STOP = {"the", "a", "an", "of", "to", "and", "is", "in", "it", "for", "on", "what", "how", "does", "do", "are",
         "with", "that", "this", "be", "as", "by", "or", "at", "where", "when", "which", "who", "why", "its"}


def build() -> ChatClientBase:
    """Return the configured chat client."""
    provider = settings.llm_provider
    if provider == "local":
        return LocalChatClient()
    if provider == "dapr":
        from dapr_agents.llm.dapr.chat import DaprChatClient

        return DaprChatClient(component_name=settings.llm_component)
    if provider == "anthropic":
        from dapr_agents.llm.anthropic.chat import AnthropicChatClient

        return AnthropicChatClient(model=settings.llm_model)
    raise ValueError(f"unknown LLM_PROVIDER {provider!r}")


def model_name() -> str:
    return LocalChatClient.model if settings.llm_provider == "local" else settings.llm_model


def text_of(response: Any) -> str:
    """Extract assistant text from whatever a chat client returned."""
    if isinstance(response, str):
        return response
    message = response.get_message() if hasattr(response, "get_message") else None
    content = getattr(message, "content", None)
    return content if isinstance(content, str) else ""


def _as_dict(message: Any) -> dict[str, Any]:
    if isinstance(message, dict):
        return message
    if hasattr(message, "model_dump"):
        return message.model_dump()
    return {"role": "user", "content": str(message)}


def _terms(text: str) -> set[str]:
    return {w for w in _WORD.findall(text.lower()) if len(w) > 1 and w not in _STOP}


def _between(text: str, start: str, end: str) -> str | None:
    i = text.find(start)
    j = text.find(end, i + len(start)) if i >= 0 else -1
    return text[i + len(start):j].strip() if j >= 0 else None


def _reply(content: str | None = None, tool_calls: list[ToolCall] | None = None) -> LLMChatResponse:
    return LLMChatResponse(
        results=[LLMChatCandidate(
            message=AssistantMessage(content=content, tool_calls=tool_calls),
            finish_reason="tool_calls" if tool_calls else "stop",
        )],
        metadata={"provider": "local", "model": LocalChatClient.model},
    )


class LocalChatClient(ChatClientBase):
    """A rule-based stand-in for a language model.

    It follows the same protocol as a real model driving the research agent:
    first it asks for a search, then it writes an answer from the passages the
    search returned, citing each one. The answer is extractive (it quotes the
    best-matching sentences) rather than generated. That is enough to exercise
    planning, tool calls, citations, memory and every workflow branch without
    an API key, and to make end-to-end tests reproducible.
    """

    provider = "local"
    api = "chat"
    model = "local-extractive-v1"
    prompty = None
    prompt_template = None

    @classmethod
    def from_prompty(cls, prompty_source: str | Path, timeout: Any = 1500) -> "LocalChatClient":
        raise NotImplementedError("LocalChatClient does not load Prompty specs")

    def generate(self, messages: Any = None, *, tools: Any = None, **kwargs: Any) -> LLMChatResponse:  # type: ignore[override]
        if isinstance(messages, (str, dict)):
            messages = [messages]
        msgs = [_as_dict(m) if not isinstance(m, str) else {"role": "user", "content": m} for m in (messages or [])]
        user_text = next((str(m.get("content") or "") for m in reversed(msgs) if m.get("role") == "user"), "")

        plan = _between(user_text, PLAN_OPEN, PLAN_CLOSE)
        if plan is not None:
            return _reply(json.dumps([plan]))

        question = _between(user_text, QUESTION_OPEN, QUESTION_CLOSE) or user_text
        tool_results = [m for m in msgs if m.get("role") == "tool"]
        if tools and not tool_results:
            call = ToolCall(id=f"call_{uuid.uuid4().hex[:12]}", type="function",
                            function=FunctionCall(name=SEARCH_TOOL, arguments=json.dumps({"query": question})))
            return _reply(tool_calls=[call])
        return _reply(self._answer(question, tool_results))

    @staticmethod
    def _answer(question: str, tool_results: list[dict[str, Any]]) -> str:
        passages: dict[int, dict[str, Any]] = {}
        for m in tool_results:
            try:
                payload = json.loads(m.get("content") or "{}")
            except (TypeError, ValueError):
                continue
            for r in payload.get("results", []) if isinstance(payload, dict) else []:
                passages.setdefault(int(r["n"]), r)
        if not passages:
            return NOTHING_FOUND

        want = _terms(question)
        scored = []
        for n, p in passages.items():
            sentences = [s.strip() for s in re.split(r"(?<=[.!?])\s+|\n+", p.get("text", "")) if len(s.strip()) > 20]
            best = max(sentences, key=lambda s: len(want & _terms(s)), default="")
            overlap = len(want & _terms(best))
            if overlap:
                scored.append((overlap, -n, n, best.lstrip("# ").strip()))
        if not scored:
            return NOTHING_FOUND
        scored.sort(reverse=True)
        lines, seen = [], set()
        for _, _, n, sentence in scored:
            if sentence in seen:  # the same passage indexed twice is cited once
                continue
            seen.add(sentence)
            lines.append(f"- {sentence} [{n}]")
            if len(lines) == 3:
                break
        return "From your documents:\n\n" + "\n".join(lines)
