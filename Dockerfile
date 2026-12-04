FROM golang:1.25-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/channel-probe ./cmd/channel-probe

FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata && adduser -D -u 10001 probe && mkdir -p /app/data && chown -R probe /app
WORKDIR /app
COPY --from=build /out/channel-probe /usr/local/bin/channel-probe
USER probe
EXPOSE 8787
VOLUME ["/app/data"]
HEALTHCHECK --interval=30s --timeout=5s CMD wget -qO- http://127.0.0.1:8787/healthz || exit 1
ENTRYPOINT ["channel-probe"]
CMD ["-config", "/app/config.yaml"]
