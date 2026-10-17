# syntax=docker/dockerfile:1
# Build:  docker build -t slotreminder --build-arg VERSION=$(git describe --tags --always --dirty) .
# The builder runs on the host's platform and cross-compiles for TARGETARCH,
# so a multi-arch image (linux/amd64 + linux/arm64) needs no emulation.
FROM --platform=$BUILDPLATFORM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
ARG TARGETOS TARGETARCH VERSION=dev
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o /out/slotreminder ./cmd/slotreminder

# tools/fake-intra for the local demo stack (docker-compose.demo.yml), built
# only when asked for: `docker build --target fake-intra`. The default
# target, the last stage below, is the deployable image and does not change.
FROM build AS build-fake-intra
ARG TARGETOS TARGETARCH
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w" -o /out/fake-intra ./tools/fake-intra

FROM gcr.io/distroless/static-debian12:nonroot AS fake-intra
COPY --from=build-fake-intra /out/fake-intra /fake-intra
COPY --from=build /src/internal/intra/testdata /fixtures
EXPOSE 8484
ENTRYPOINT ["/fake-intra", "-fixtures", "/fixtures"]

# Runtime: no shell, no package manager. CA roots and tzdata come with the
# base image (the binary embeds tzdata as well); runs as nonroot (uid 65532).
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/slotreminder /slotreminder
EXPOSE 8080
ENTRYPOINT ["/slotreminder"]
CMD ["serve"]
HEALTHCHECK --interval=30s --timeout=5s --start-period=15s --retries=3 CMD ["/slotreminder", "healthcheck"]
