FROM golang:1.26-alpine AS builder

WORKDIR /src
COPY main.go ./

RUN go mod init github.com/agency/factory-plugin-webhook-sink \
    && CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/webhook-sink .

FROM scratch

COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=builder /out/webhook-sink /usr/local/bin/webhook-sink
COPY plugin.yaml /plugin.yaml

EXPOSE 8080

ENTRYPOINT ["/usr/local/bin/webhook-sink"]
CMD ["--listen", ":8080"]
