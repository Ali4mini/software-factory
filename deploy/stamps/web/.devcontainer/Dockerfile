# Web/Go devcontainer sandbox for {{.ProjectName}}
# Baked Node.js 22 + Go/git toolchain with non-root dev user and zero secrets.
FROM node:22-bookworm-slim

ARG DEBIAN_FRONTEND=noninteractive

RUN apt-get update && apt-get install -y --no-install-recommends \
    bash \
    ca-certificates \
    curl \
    git \
    gnupg \
    golang-go \
    openssh-client \
  && rm -rf /var/lib/apt/lists/*

RUN deluser --remove-home node >/dev/null 2>&1 || true \
  && groupadd --gid 1000 dev \
  && useradd --uid 1000 --gid 1000 -m -s /bin/bash dev \
  && mkdir -p /workspace \
  && chown -R dev:dev /workspace

USER dev
# Optional: install the official Antigravity CLI (`agy`) when using `harness: antigravity`:
# RUN curl -fsSL https://antigravity.google/cli/install.sh | bash
# ENV PATH="/home/dev/.local/bin:${PATH}"
# Optional: install the Cursor CLI (`agent`) when using `harness: cursor`:
# RUN curl https://cursor.com/install -fsS | bash
# ENV PATH="/home/dev/.local/bin:${PATH}"
WORKDIR /workspace
