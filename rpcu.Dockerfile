# RPCU build of jellysweep: compiles the fork from source and ships it on the
# same distroless base and layout as upstream's release.Dockerfile, so the
# image is a drop-in replacement for ghcr.io/jon4hz/jellysweep.
# templ output and the Tailwind CSS are committed, so only Go is needed here.
FROM golang:1.27@sha256:f20d83a83e18dbd2a4714b8ffd4b30b287b6243962dd75608e86abcc63ba4efc AS build

WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY . .
ARG VERSION=devel
ARG COMMIT=none
ARG DATE=unknown
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath \
      -ldflags "-s -w \
        -X github.com/jon4hz/jellysweep/internal/version.Version=${VERSION} \
        -X github.com/jon4hz/jellysweep/internal/version.Commit=${COMMIT} \
        -X github.com/jon4hz/jellysweep/internal/version.Date=${DATE} \
        -X github.com/jon4hz/jellysweep/internal/version.BuiltBy=rpcu" \
      -o /out/jellysweep .

FROM gcr.io/distroless/static@sha256:15f8637509792e05b97d83451b0b6ccfa4abd548f997e406ac1e72c87fe1fa78

WORKDIR /app
VOLUME /app/data

# workaround to prevent slowness in docker when running with a tty
ENV CI="1"

EXPOSE 3002/tcp

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD ["/usr/local/bin/jellysweep", "healthcheck"]

ENTRYPOINT [ "/usr/local/bin/jellysweep"]
CMD [ "serve" ]

COPY --from=build /out/jellysweep /usr/local/bin/jellysweep
