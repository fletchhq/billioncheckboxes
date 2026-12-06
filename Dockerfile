# syntax=docker/dockerfile:1
#
# One Billion Checkboxes: a static CGO_ENABLED=0 binary on distroless.
# Builds natively on the build machine and cross-compiles for the target
# (linux/amd64 for the Vultr VPS):
#
#   docker buildx build --platform linux/amd64 -t billioncheckboxes .
#
# The grid file and SQLite databases live in /app/storage: mount a volume
# there, and run one container per volume (the grid file takes a lock).

FROM --platform=$BUILDPLATFORM golang:1.27 AS build
ARG TARGETOS=linux
ARG TARGETARCH=amd64
WORKDIR /src
ENV CGO_ENABLED=0
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/root/.cache/go-build \
    --mount=type=cache,target=/go/pkg/mod \
    go mod download && go install github.com/fletchhq/fletch/cmd/fletch@v0.3.0
COPY . .
RUN --mount=type=cache,target=/root/.cache/go-build \
    --mount=type=cache,target=/go/pkg/mod \
    fletch assets build && \
    GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/billioncheckboxes . && \
    mkdir -p /out/storage

FROM gcr.io/distroless/static-debian12:nonroot
WORKDIR /app
COPY --from=build /out/billioncheckboxes /app/billioncheckboxes
COPY --from=build /src/config /app/config
COPY --from=build /src/database /app/database
COPY --from=build /src/public /app/public
COPY --from=build --chown=nonroot:nonroot /out/storage /app/storage
ENV FLETCH_ENV=production \
    PORT=8080 \
    GOMAXPROCS=2 \
    GOMEMLIMIT=1500MiB
EXPOSE 8080
VOLUME ["/app/storage"]
USER nonroot:nonroot
STOPSIGNAL SIGTERM
ENTRYPOINT ["/app/billioncheckboxes"]
CMD ["serve"]
