# syntax=docker/dockerfile:1.7
# docker build -f build/web.Dockerfile .
FROM node:22-alpine AS build
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
# The lock file pins every transitive dependency, so rebuilds are reproducible.
# Behind a TLS-inspecting proxy, pass its CA: --secret id=extra_ca,src=/path/to/ca.pem
RUN --mount=type=secret,id=extra_ca,required=false \
    if [ -s /run/secrets/extra_ca ]; then export NODE_EXTRA_CA_CERTS=/run/secrets/extra_ca; fi; \
    npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run build

FROM nginxinc/nginx-unprivileged:stable-alpine
LABEL org.opencontainers.image.title="durable-ai-web"
USER root
RUN rm -rf /usr/share/nginx/html/* /etc/nginx/conf.d/*
COPY web/nginx/nginx.conf /etc/nginx/nginx.conf
COPY web/nginx/site.conf.template /etc/nginx/templates/site.conf.template
COPY --from=build /src/web/dist /usr/share/nginx/html
# The entrypoint renders the site template into /tmp, the one writable path,
# so the root filesystem can be read-only. CSP_CONNECT_SRC is the
# Content-Security-Policy connect-src list; override it when config.json points
# at an issuer, API or object store on another origin.
ENV NGINX_ENVSUBST_OUTPUT_DIR=/tmp \
    NGINX_ENVSUBST_FILTER=^CSP_ \
    CSP_CONNECT_SRC="'self'"
USER 101:101
EXPOSE 8080
