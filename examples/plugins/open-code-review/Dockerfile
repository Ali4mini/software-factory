FROM alpine:3.21

RUN apk add --no-cache bash python3 ca-certificates

WORKDIR /app
COPY plugin.yaml entrypoint.sh ./
RUN chmod +x /app/entrypoint.sh

EXPOSE 8080

ENTRYPOINT ["/app/entrypoint.sh"]
