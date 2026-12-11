FROM node:22-bookworm-slim

# The participant's own official CLI; no Akmatori agent framework or OAuth proxy.
RUN npm install --global @openai/codex@0.177.1 \
    && npm cache clean --force \
    && mkdir -p /run/keepalive /workspace /home/node/.codex \
    && touch /run/keepalive/auth.json \
    && chown -R node:node /run/keepalive /workspace /home/node/.codex \
    && printf '%s\n' '#!/bin/sh' 'set -eu' 'umask 077' \
       'mkdir -p "$CODEX_HOME"' \
       'cp /run/keepalive/auth.json "$CODEX_HOME/auth.json"' \
       'exec codex "$@"' > /usr/local/bin/keepalive-codex \
    && chmod 0755 /usr/local/bin/keepalive-codex

# Node bundles its own TLS roots; the official Rust Codex client instead loads
# the operating system trust store for account discovery and provider requests.
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates \
    && rm -rf /var/lib/apt/lists/*

# Some official models still advertise apply_patch with shell tools disabled.
# This immutable, admin-enforced read denial protects authentication files from
# native tool filesystem access; Codex's own authentication loader is separate.
RUN mkdir -p /etc/codex \
    && printf '%s\n' '[permissions.filesystem]' \
       'deny_read = ["/home/node/.codex/auth.json", "/run/keepalive/auth.json", "/proc", "/sys"]' \
       > /etc/codex/requirements.toml \
    && chmod 0444 /etc/codex/requirements.toml

ENV HOME=/home/node CODEX_HOME=/home/node/.codex
USER 1000:1000
WORKDIR /workspace
ENTRYPOINT ["/usr/local/bin/keepalive-codex"]
