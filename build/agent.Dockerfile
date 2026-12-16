# syntax=docker/dockerfile:1.7
# docker build -f build/agent.Dockerfile .
FROM python:3.15-slim AS build
ENV PIP_DISABLE_PIP_VERSION_CHECK=1 PIP_NO_CACHE_DIR=1
RUN python -m venv /venv
COPY services/agent/requirements.lock /tmp/requirements.lock
# The lock file pins every transitive dependency, so rebuilds are reproducible.
# Behind a TLS-inspecting proxy, pass its CA: --secret id=extra_ca,src=/path/to/ca.pem
RUN --mount=type=secret,id=extra_ca,required=false \
    if [ -s /run/secrets/extra_ca ]; then export PIP_CERT=/run/secrets/extra_ca; fi; \
    /venv/bin/pip install -r /tmp/requirements.lock
COPY services/agent/src/agent /app/agent
RUN /venv/bin/python -m compileall -q /venv/lib /app

FROM python:3.15-slim
LABEL org.opencontainers.image.title="durable-ai-agent"
ENV PYTHONUNBUFFERED=1 PYTHONDONTWRITEBYTECODE=1 PYTHONPATH=/app HOME=/tmp
COPY --from=build /venv /venv
COPY --from=build /app /app
USER 65532:65532
ENTRYPOINT ["/venv/bin/python", "-m", "agent.main"]
