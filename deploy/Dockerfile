# syntax=docker/dockerfile:1

FROM golang:alpine AS builder

ARG VERSION=dev
ARG GOPROXY=https://goproxy.io,direct
ENV CGO_ENABLED=0 \
    GOOS=linux \
    GOTOOLCHAIN=auto \
    GOPROXY=${GOPROXY}

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN mkdir -p /out && \
    go build -trimpath -ldflags "-s -w -X main.Version=${VERSION}" -o /out/factory ./cmd/factory && \
    go build -trimpath -ldflags "-s -w" -o /out/factory-tool ./cmd/factory-tool && \
    go build -trimpath -ldflags "-s -w -X main.Version=${VERSION}" -o /out/factory-overview ./cmd/factory-overview && \
    go build -trimpath -ldflags "-s -w" -o /out/factory-plugin-github ./plugins/github && \
    go build -trimpath -ldflags "-s -w" -o /out/factory-plugin-planner ./plugins/planner && \
    go build -trimpath -ldflags "-s -w" -o /out/factory-plugin-coder ./plugins/coder && \
    go build -trimpath -ldflags "-s -w" -o /out/factory-plugin-reviewer ./plugins/reviewer && \
    go build -trimpath -ldflags "-s -w" -o /out/factory-plugin-release ./plugins/release && \
    go build -trimpath -ldflags "-s -w" -o /out/factory-plugin-retro ./plugins/retro && \
    go build -trimpath -ldflags "-s -w" -o /out/factory-plugin-chat ./plugins/chat

FROM node:24-alpine

ARG ALPINE_MIRROR=mirror.arvancloud.ir

RUN sed -i "s|dl-cdn.alpinelinux.org|${ALPINE_MIRROR}|g" /etc/apk/repositories && \
    apk add --no-cache git ca-certificates tzdata openssh-client gnupg docker-cli bash python3 && \
    npm install -g @anthropic-ai/claude-code @openai/codex opencode-ai && \
    npm cache clean --force && \
    mkdir -p /data /etc/factory

COPY --from=builder /out/factory /usr/local/bin/factory
COPY --from=builder /out/factory-tool /usr/local/bin/factory-tool
COPY --from=builder /out/factory-overview /usr/local/bin/factory-overview
COPY --from=builder /out/factory-plugin-github /usr/local/bin/factory-plugin-github
COPY --from=builder /out/factory-plugin-planner /usr/local/bin/factory-plugin-planner
COPY --from=builder /out/factory-plugin-coder /usr/local/bin/factory-plugin-coder
COPY --from=builder /out/factory-plugin-reviewer /usr/local/bin/factory-plugin-reviewer
COPY --from=builder /out/factory-plugin-release /usr/local/bin/factory-plugin-release
COPY --from=builder /out/factory-plugin-retro /usr/local/bin/factory-plugin-retro
COPY --from=builder /out/factory-plugin-chat /usr/local/bin/factory-plugin-chat

EXPOSE 8080

ENTRYPOINT ["/usr/local/bin/factory"]
CMD ["serve", "--config", "/etc/factory/factory.yaml", "--state-dir", "/data", "--plugins-dir", "/usr/local/bin"]
