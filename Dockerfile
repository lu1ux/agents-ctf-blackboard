# syntax=docker/dockerfile:1.7
# Agents CTF Blackboard — single static binary, distroless runtime, non-root.
#
# Base images are overridable for networks that cannot reach Docker Hub /
# gcr.io directly, e.g. from mainland China:
#   docker compose build \
#     --build-arg GO_IMAGE=docker.1ms.run/library/golang:1.26-alpine \
#     --build-arg RUNTIME_IMAGE=gcr.nju.edu.cn/distroless/static-debian12:nonroot
# (or set GO_IMAGE / RUNTIME_IMAGE in .env — see docker-compose.yml)

ARG GO_IMAGE=golang:1.26-alpine
ARG RUNTIME_IMAGE=gcr.io/distroless/static-debian12:nonroot

FROM ${GO_IMAGE} AS build
# Optional Go module proxy, e.g. GOPROXY=https://goproxy.cn,direct in China.
ARG GOPROXY=""
WORKDIR /src
COPY go.mod go.sum ./
RUN if [ -n "$GOPROXY" ]; then go env -w GOPROXY="$GOPROXY"; fi && go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/abb ./cmd/agents-ctf-blackboard

FROM ${RUNTIME_IMAGE}
COPY --from=build /out/abb /agents-ctf-blackboard
# distroless runs as UID 65532 and has no shell, so /data ownership is set
# here via COPY --chown: Docker seeds a fresh named volume with the image
# directory's owner, letting SQLite create /data/actfbb.db.
COPY --chown=65532:65532 deploy/data /data
VOLUME ["/data"]
EXPOSE 8848
# Everything else (admin bootstrap, public URL, trusted proxies, cookie
# secure) comes from ACTFBB_* env — see .env.example.
ENTRYPOINT ["/agents-ctf-blackboard", "--listen", "0.0.0.0:8848", "--db", "/data/actfbb.db", "--artifacts", "/data/artifacts"]
