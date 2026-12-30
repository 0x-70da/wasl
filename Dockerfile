# syntax=docker/dockerfile:1
FROM golang:1.24-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /wasl ./cmd/wasl

FROM alpine:3.21
RUN addgroup -S wasl && adduser -S -G wasl wasl && mkdir -p /data && chown wasl:wasl /data
COPY --from=build /wasl /usr/local/bin/wasl
USER wasl
ENV WASL_ADDR=:8080 WASL_DATA=/data/state.json
VOLUME ["/data"]
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s \
  CMD wget -qO- http://127.0.0.1:8080/v1/health || exit 1
ENTRYPOINT ["/usr/local/bin/wasl"]
