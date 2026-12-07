ARG NODE_VERSION=22-bookworm
# go.mod requires go >= 1.27 — CI's docker.yml does not pass GO_VERSION, and if the
# default is lower than go.mod's, `go mod download` fails outright (GOTOOLCHAIN=local does not auto-upgrade)
ARG GO_VERSION=1.27-bookworm
# Image version: CI (.github/workflows/docker.yml) passes tag/branch/sha; local builds default to dev.
# Injected into the binary as main.version (a var in cmd/cockpit/main.go, visible via `cockpit version`)
ARG VERSION=dev

FROM node:${NODE_VERSION} AS web-builder
WORKDIR /src/web

# The repo has no packageManager field, so corepack would pick the "known latest" pnpm — pin the version,
# so an upstream release one day does not break the frozen install. 11.19.0 = the version verified
# against lockfileVersion 9.0 in local/CI runs (corepack prepare is deprecated in newer corepack,
# going straight through a global npm install is more reliable)
RUN npm install -g pnpm@11.19.0 && pnpm --version
# pnpm-workspace.yaml must enter the image alongside the lockfile: overrides are defined in it,
# and omitting it makes it inconsistent with the lockfile record, so frozen install fails with CONFIG_MISMATCH
COPY web/package.json web/pnpm-lock.yaml web/pnpm-workspace.yaml ./
RUN pnpm install --frozen-lockfile

COPY web ./
RUN pnpm build

FROM golang:${GO_VERSION} AS go-builder
ARG VERSION
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
# CGO_ENABLED=1: SQLite goes through mattn/go-sqlite3 (the database layer is locked into cgo, see docs)
RUN CGO_ENABLED=1 GOOS=linux go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/cockpit ./cmd/cockpit

FROM debian:bookworm-slim AS runtime

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl libsqlite3-0 tzdata \
    && rm -rf /var/lib/apt/lists/* \
    && addgroup --system cockpit \
    && adduser --system --ingroup cockpit --home /data --no-create-home cockpit \
    && mkdir -p /app/web /data /etc/cockpit \
    && chown -R cockpit:cockpit /app /data

COPY --from=go-builder /out/cockpit /usr/local/bin/cockpit
COPY --from=web-builder /src/web/dist /app/web
COPY deployments/docker/config.yaml /etc/cockpit/config.yaml
COPY deployments/docker/entrypoint.sh /usr/local/bin/cockpit-entrypoint

RUN chmod 755 /usr/local/bin/cockpit /usr/local/bin/cockpit-entrypoint

ENV COCKPIT_CONFIG=/etc/cockpit/config.yaml
ENV STATIC_DIR=/app/web
ENV TZ=Asia/Shanghai

USER cockpit
WORKDIR /data
EXPOSE 9000

HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
  CMD curl -fsS http://127.0.0.1:9000/health >/dev/null || exit 1

ENTRYPOINT ["cockpit-entrypoint"]
CMD ["cockpit", "server", "-config", "/etc/cockpit/config.yaml"]
