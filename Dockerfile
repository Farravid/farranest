# syntax=docker/dockerfile:1
# Multi-arch: docker buildx build --platform linux/amd64,linux/arm64 -t ghcr.io/farravid/farranest:latest .

FROM --platform=$BUILDPLATFORM node:24-alpine AS web
WORKDIR /src
COPY package.json package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY index.html vite.config.ts tsconfig*.json ./
COPY public ./public
COPY src ./src
RUN npm run build

# Debian (glibc), not Alpine: farranest-agent loads NVML with purego, so the
# binary is dynamic and carries the toolchain's loader. Built on Alpine it
# asked for /lib/ld-musl-x86_64.so.1 and would not start on Debian or Ubuntu (203/EXEC).
FROM --platform=$BUILDPLATFORM golang:1.27-bookworm AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=0.1.0
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY web.go agentdist.go ./
COPY deploy/agent ./deploy/agent
COPY cmd ./cmd
COPY internal ./internal
COPY --from=web /src/dist ./dist
# A push whose tests fail must not deploy: the build stops here, before the
# image the update script swaps in exists. Root and no Docker here: a test
# that needs either skips itself.
RUN go test ./...
# Besides farranest and the agent for this platform, every agent build goes into
# /out/agents so the hub can offer it for download (/api/v1/agent/download/…).
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/farranest ./cmd/farranest \
 && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/farranest-agent ./cmd/farranest-agent \
 && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/farranest-scanner ./cmd/farranest-scanner \
 && mkdir -p /out/data /out/agent-state /out/agents \
 && for t in linux/amd64 linux/arm64; do \
      os=${t%/*}; arch=${t#*/}; \
      CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" \
        -o /out/agents/farranest-agent-$os-$arch ./cmd/farranest-agent; \
    done

# farranest-agent in a container (compose profile "agent"). Build with --target agent.
# The native systemd install (deploy/systemd) is preferred on the hub's host.
# base (not static): the agent loads libnvidia-ml at run time through the
# system's dynamic loader, so it needs glibc even though it is built without CGO.
FROM gcr.io/distroless/base-debian12:nonroot AS agent
COPY --from=build /out/farranest-agent /usr/local/bin/farranest-agent
COPY --from=build --chown=65532:65532 /out/agent-state /var/lib/farranest-agent
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/farranest-agent"]
CMD ["run"]

# farranest-scanner (phase 4). Static binary; runs as root inside the container
# with only NET_RAW (see docker-compose.yml for why not setcap).
FROM gcr.io/distroless/static:latest AS scanner
COPY --from=build /out/farranest-scanner /usr/local/bin/farranest-scanner
ENTRYPOINT ["/usr/local/bin/farranest-scanner"]

FROM gcr.io/distroless/base-debian12:nonroot AS hub
COPY --from=build /out/farranest /usr/local/bin/farranest
COPY --from=build /out/agents /usr/local/share/farranest/agents
# A named volume mounted here inherits this ownership, so the non-root user can write.
COPY --from=build --chown=65532:65532 /out/data /data
# All interfaces inside the container, so Docker can publish the port; the
# compose publishes it on the host's loopback only.
ENV FARRANEST_ADDR=:8080 \
    FARRANEST_DATA_DIR=/data \
    GOMEMLIMIT=120MiB
USER 65532:65532
EXPOSE 8080
VOLUME ["/data"]
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 CMD ["/usr/local/bin/farranest", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/farranest"]
CMD ["serve"]
