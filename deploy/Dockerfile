# Multi-stage, multi-target build for every deployable piece of the pipeline.
# Build from the repository root, selecting the piece with --target:
#
#   docker build -f deploy/Dockerfile --target whserver  -t cicd/whserver  .
#   docker build -f deploy/Dockerfile --target worker    -t cicd/worker    .
#   docker build -f deploy/Dockerfile --target apiserver -t cicd/apiserver .
#
# One Dockerfile (rather than three) so the Go build stage — module download
# and compilation — is shared and cached across all three images.

# --- Go build stage ---------------------------------------------------------
FROM golang:1.26-alpine AS gobuild
WORKDIR /src

# Module downloads cache independently of source edits.
COPY go.mod go.sum ./
RUN go mod download

COPY engine/ engine/
COPY store/ store/
COPY WebhookServer/ WebhookServer/
COPY worker/ worker/
COPY APIServer/ APIServer/

# Static binaries: the runtime images below have no libc.
ENV CGO_ENABLED=0
RUN go build -o /out/whserver ./WebhookServer \
 && go build -o /out/worker ./worker \
 && go build -o /out/apiserver ./APIServer

# --- Frontend build stage ----------------------------------------------------
FROM node:24-alpine AS webbuild
WORKDIR /web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

# --- Runtime images -----------------------------------------------------------
# alpine rather than scratch: ca-certificates for HTTPS (GitHub, and Postgres
# with TLS), plus a shell for debugging. The engine's "requires sh" rule is
# about *job* images, not these.

FROM alpine:3.22 AS whserver
RUN apk add --no-cache ca-certificates
COPY --from=gobuild /out/whserver /usr/local/bin/whserver
EXPOSE 8080
ENTRYPOINT ["whserver"]

FROM alpine:3.22 AS worker
RUN apk add --no-cache ca-certificates
COPY --from=gobuild /out/worker /usr/local/bin/worker
ENTRYPOINT ["worker"]

FROM alpine:3.22 AS apiserver
RUN apk add --no-cache ca-certificates
COPY --from=gobuild /out/apiserver /usr/local/bin/apiserver
# The API server doubles as the frontend's web server (one origin, no CORS).
COPY --from=webbuild /web/dist /srv/www
ENV STATIC_DIR=/srv/www
EXPOSE 8081
ENTRYPOINT ["apiserver"]
