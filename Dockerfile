# syntax=docker/dockerfile:1

FROM node:22-bookworm-slim AS frontend

WORKDIR /src/frontend
COPY frontend/package*.json ./
RUN npm ci --no-audit --no-fund
COPY frontend/ ./
RUN npm run build

FROM golang:1.24-bookworm AS build

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN rm -rf ./internal/web/appdist
COPY --from=frontend /src/frontend/dist ./internal/web/appdist
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath \
    -ldflags="-s -w -X main.version=${VERSION}" \
    -o /out/skill-web ./cmd/skill-web
RUN mkdir -p /out/data /out/imports /out/tmp /out/secrets \
    && chown 65532:65532 /out/data /out/imports \
    && chmod 1777 /out/tmp

FROM scratch

ARG VERSION=dev
LABEL org.opencontainers.image.title="private-skill-hub" \
      org.opencontainers.image.version="${VERSION}"

WORKDIR /app
COPY --from=build /out/skill-web /app/skill-web
COPY --from=build /etc/passwd /etc/passwd
COPY --from=build /etc/group /etc/group
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build --chown=65532:65532 /out/data /data
COPY --from=build --chown=65532:65532 /out/imports /srv/skill-imports
COPY --from=build /out/tmp /tmp
COPY --from=build /out/secrets /run/secrets

USER 65532:65532
EXPOSE 8080
ENV SKILLS_LISTEN_ADDR=0.0.0.0:8080 \
    SKILLS_DATA_DIR=/data \
    SKILLS_IMPORT_ROOT=/srv/skill-imports \
    SKILLS_ACCESS_PASSWORD_FILE=/run/secrets/skills_access_password
HEALTHCHECK --interval=30s --timeout=3s --start-period=10s --retries=3 \
    CMD ["/app/skill-web", "-healthcheck"]
ENTRYPOINT ["/app/skill-web"]
