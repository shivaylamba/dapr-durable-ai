"""Process configuration, read once from the environment."""

from __future__ import annotations

import os
from dataclasses import dataclass, field


def _int(name: str, default: int) -> int:
    try:
        return int(os.environ.get(name, default))
    except ValueError:
        return default


@dataclass(frozen=True)
class Settings:
    port: int = field(default_factory=lambda: _int("PORT", 8080))
    mongodb_uri: str = field(default_factory=lambda: os.environ.get("MONGODB_URI", ""))
    mongodb_db: str = field(default_factory=lambda: os.environ.get("MONGODB_DB", "durable_ai"))

    # "local" needs no API key and is deterministic (development, CI).
    # "dapr" calls the Dapr Conversation API component named by llm_component.
    # "anthropic" calls the Anthropic API directly with ANTHROPIC_API_KEY.
    llm_provider: str = field(default_factory=lambda: os.environ.get("LLM_PROVIDER", "local"))
    llm_component: str = field(default_factory=lambda: os.environ.get("LLM_COMPONENT", "llm"))
    llm_model: str = field(default_factory=lambda: os.environ.get("LLM_MODEL", "claude-opus-5-5"))

    knowledge_app_id: str = field(default_factory=lambda: os.environ.get("KNOWLEDGE_APP_ID", "knowledge"))
    memory_store: str = field(default_factory=lambda: os.environ.get("MEMORY_STORE", "agentmemory"))
    max_iterations: int = field(default_factory=lambda: _int("AGENT_MAX_ITERATIONS", 8))
    search_top_n: int = field(default_factory=lambda: _int("SEARCH_TOP_N", 5))
    memory_turns: int = field(default_factory=lambda: _int("MEMORY_TURNS", 3))

    dapr_http_port: int = field(default_factory=lambda: _int("DAPR_HTTP_PORT", 3500))
    dapr_api_token: str = field(default_factory=lambda: os.environ.get("DAPR_API_TOKEN", ""))
    app_api_token: str = field(default_factory=lambda: os.environ.get("APP_API_TOKEN", ""))


settings = Settings()
