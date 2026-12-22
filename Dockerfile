# syntax=docker/dockerfile:1

FROM node:22-alpine AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/web/dist ./web/dist
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X github.com/errordlien/honeycomb/internal/api.Version=${VERSION}" -o /out/honeycomb ./cmd/honeycomb

FROM alpine:3.25
RUN apk add --no-cache ca-certificates tzdata
COPY --from=build /out/honeycomb /usr/local/bin/honeycomb
ENV HONEYCOMB_DATA_DIR=/data \
    HONEYCOMB_LISTEN=:8080
VOLUME /data
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s \
  CMD wget -qO- http://127.0.0.1:8080/api/state >/dev/null || exit 1
LABEL org.opencontainers.image.title="Honeycomb" \
      org.opencontainers.image.description="Matrix server, bridges and push in one place, run from a web UI. Part of Hive." \
      org.opencontainers.image.source="https://github.com/errordlien/Honeycomb" \
      org.opencontainers.image.licenses="AGPL-3.0-only"
# Runs as root inside the container so it can hand service folders to the
# UID/GID chosen in settings (99:100 on Unraid). It has no Docker access of
# its own beyond what the socket proxy allows.
ENTRYPOINT ["/usr/local/bin/honeycomb"]
