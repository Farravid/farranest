# syntax=docker/dockerfile:1
# Multi-arch: docker buildx build --platform linux/amd64,linux/arm64 -t ghcr.io/farravid/farranest:latest .

FROM --platform=$BUILDPLATFORM node:24-alpine AS web
WORKDIR /src
COPY package.json package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY index.html vite.config.ts tsconfig*.json ./
COPY scripts/gzip-dist.mjs ./scripts/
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
COPY web.go agentdist.go docs.go ./
COPY deploy/agent ./deploy/agent
# The assistants search the docs (docs.go).
COPY website/src/content/docs ./website/src/content/docs
# The public status page reuses the web's colors, fonts and icon (web.go).
COPY public/icon.svg ./public/
COPY src/styles/tokens.css ./src/styles/
COPY src/assets/fonts ./src/assets/fonts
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
 && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/farranest-archify ./cmd/farranest-archify \
 && mkdir -p /out/data /out/agent-state /out/agents \
 && for t in linux/amd64 linux/arm64 windows/amd64; do \
      os=${t%/*}; arch=${t#*/}; ext=; [ $os = windows ] && ext=.exe; \
      CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" \
        -o /out/agents/farranest-agent-$os-$arch$ext ./cmd/farranest-agent; \
    done

# The agents the hub offers. A release takes the files of its GitHub release
# instead of the ones just built, so the hashes the hub puts in the enrollment
# command are those of the release too. The file "release" tells the hub.
FROM build AS agents
ARG AGENT_RELEASE=
RUN if [ -n "$AGENT_RELEASE" ]; then \
      cd /out/agents && rm -f -- * \
      && for f in farranest-agent-linux-amd64 farranest-agent-linux-arm64 farranest-agent-windows-amd64.exe checksums.txt; do \
        curl -fsSL --retry 3 -o "$f" "https://github.com/farravid/farranest/releases/download/$AGENT_RELEASE/$f" || exit 1; \
      done \
      && for f in farranest-agent-linux-amd64 farranest-agent-linux-arm64 farranest-agent-windows-amd64.exe; do \
        grep "  $f\$" checksums.txt | sha256sum -c --strict - || exit 1; \
      done \
      && rm checksums.txt && chmod 755 farranest-agent-* && echo "$AGENT_RELEASE" > release; \
    fi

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

# archify (Apache-2.0, third_party/archify), pinned by tag and checksum.
# scripts/update-archify.sh moves both. Plain JavaScript with no runtime
# npm dependencies: the archify/ folder of the release tarball is all it needs.
FROM --platform=$BUILDPLATFORM debian:bookworm-slim AS archify-src
ARG ARCHIFY_VERSION=3.4.0
ARG ARCHIFY_SHA256=ba02e3731781ee03da70030ace91ef6da70821ca65b249d4375802a062662f80
ADD https://codeload.github.com/tt-a1i/archify/tar.gz/refs/tags/v${ARCHIFY_VERSION} /archify.tgz
RUN echo "${ARCHIFY_SHA256}  /archify.tgz" | sha256sum -c - \
 && mkdir /opt/archify \
 && tar -xzf /archify.tgz -C /opt/archify --strip-components=2 "archify-${ARCHIFY_VERSION}/archify"

# farranest-archify (compose profile "map"): renders the homelab map's
# diagrams with archify and Chromium for the hub, over a socket. No network.
FROM node:24-bookworm-slim AS archify
RUN apt-get update \
 && apt-get install -y --no-install-recommends chromium fonts-liberation \
 && rm -rf /var/lib/apt/lists/*
COPY --from=archify-src --chown=0:0 --chmod=a=rX /opt/archify /opt/archify
COPY --from=build /out/farranest-archify /usr/local/bin/farranest-archify
# Chromium cannot use its own sandbox as non-root with no-new-privileges; the
# container (no network, read-only, no capabilities) is the boundary instead.
ENV ARCHIFY_DIR=/opt/archify \
    ARCHIFY_CHROME=/usr/bin/chromium \
    ARCHIFY_CHROME_NO_SANDBOX=1 \
    ARCHIFY_UPDATE_CHECK_DISABLED=1 \
    ARCHIFY_UPDATE_NOTICE_DISABLED=1
USER 65532:65532
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 CMD ["/usr/local/bin/farranest-archify", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/farranest-archify"]

FROM gcr.io/distroless/base-debian12:nonroot AS hub
COPY --from=build /out/farranest /usr/local/bin/farranest
COPY --from=agents /out/agents /usr/local/share/farranest/agents
# A named volume mounted here inherits this ownership, so the non-root user can write.
COPY --from=build --chown=65532:65532 /out/data /data
# All interfaces inside the container, so Docker can publish the port; the
# compose publishes it on the host's loopback only.
ENV FARRANEST_ADDR=:8080 \
    FARRANEST_STATUS_ADDR=:8081 \
    FARRANEST_DATA_DIR=/data \
    GOMEMLIMIT=120MiB
USER 65532:65532
# 8081 is the public status page: closed until a person turns it on.
EXPOSE 8080 8081
VOLUME ["/data"]
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 CMD ["/usr/local/bin/farranest", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/farranest"]
CMD ["serve"]
