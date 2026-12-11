# syntax=docker/dockerfile:1
FROM golang:1.25-alpine AS builder

WORKDIR /src

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod,sharing=locked \
    go mod download

# Targeted source copies keep local credentials, lab state and operator data
# out of build layers. The repository .dockerignore also excludes local data.
COPY cmd/akmatori/ ./cmd/akmatori/
COPY internal/ ./internal/
COPY docs/embed.go docs/openapi.yaml ./docs/
RUN --mount=type=cache,target=/go/pkg/mod,sharing=locked \
    --mount=type=cache,target=/root/.cache/go-build,sharing=locked \
    CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/akmatori ./cmd/akmatori

FROM alpine:3.22

# Match the upstream API's runtime features: git mirrors, SSH, PDF extraction
# and timezone/CA support. Codex remains in its separate worker container.
RUN apk add --no-cache ca-certificates git openssh-client poppler-utils tzdata \
    && addgroup -g 1000 akmatori \
    && adduser -u 1000 -G akmatori -h /home/akmatori -s /bin/sh -D akmatori \
    && mkdir -p /akmatori \
    && chown akmatori:akmatori /akmatori

WORKDIR /home/akmatori
COPY --from=builder --chown=1000:1000 /out/akmatori ./akmatori
COPY --chmod=755 scripts/api-entrypoint.sh /usr/local/bin/api-entrypoint.sh

USER 1000:1000
EXPOSE 3000

HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
    CMD wget -q --proxy=off --spider http://localhost:3000/health || exit 1

ENTRYPOINT ["api-entrypoint.sh"]
CMD ["./akmatori"]
