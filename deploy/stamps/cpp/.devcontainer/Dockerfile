# C/C++ devcontainer sandbox for {{.ProjectName}}
# Baked clang, gcc, cmake, ninja, clang-tidy, ccache, and ASan/UBSan runtime libs with zero secrets.
FROM debian:bookworm-slim

ARG DEBIAN_FRONTEND=noninteractive

RUN apt-get update && apt-get install -y --no-install-recommends \
    build-essential \
    ca-certificates \
    ccache \
    clang \
    clang-tidy \
    cmake \
    gcc \
    g++ \
    git \
    gnupg \
    libasan8 \
    libubsan1 \
    llvm \
    ninja-build \
    openssh-client \
  && rm -rf /var/lib/apt/lists/*

ENV CCACHE_DIR=/cache/ccache \
    PATH="/usr/lib/ccache:${PATH}" \
    ASAN_OPTIONS="detect_leaks=1:halt_on_error=1" \
    UBSAN_OPTIONS="print_stacktrace=1:halt_on_error=1"

RUN groupadd --gid 1000 dev \
  && useradd --uid 1000 --gid 1000 -m -s /bin/bash dev \
  && mkdir -p /workspace /cache/ccache \
  && chown -R dev:dev /workspace /cache/ccache

USER dev
# Optional: install the official Antigravity CLI (`agy`) when using `harness: antigravity`
# (requires `curl` in the apt-get list above):
# RUN curl -fsSL https://antigravity.google/cli/install.sh | bash
# ENV PATH="/home/dev/.local/bin:${PATH}"
# Optional: install the Cursor CLI (`agent`) when using `harness: cursor`
# (requires `curl` in the apt-get list above):
# RUN curl https://cursor.com/install -fsS | bash
# ENV PATH="/home/dev/.local/bin:${PATH}"
WORKDIR /workspace
