# syntax=docker/dockerfile:1

# Build the static Go binary on the builder's own platform, then assemble the
# minimal runtime image for the requested target platform.
FROM --platform=$BUILDPLATFORM golang:1.27.5-bookworm AS build

ARG TARGETOS=linux
ARG TARGETARCH
ARG VERSION=dev
ARG COMMIT=unknown
ARG SOURCE_DATE_EPOCH=0
ARG MODULE=github.com/nugweb/vitawatt

ENV SOURCE_DATE_EPOCH=${SOURCE_DATE_EPOCH}

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -buildvcs=false \
    -ldflags="-s -w -X ${MODULE}/internal/version.Version=${VERSION} -X ${MODULE}/internal/version.Commit=${COMMIT}" \
    -o /out/vitawatt ./cmd/vitawatt \
 && mkdir -p /out/data \
 && chown 65532:65532 /out/data

FROM gcr.io/distroless/static-debian12:nonroot

# The image has no shell or package manager. The healthcheck runs the binary's
# own subcommand, so it works in distroless too.
COPY --from=build --chown=65532:65532 /out/vitawatt /vitawatt
COPY --from=build --chown=65532:65532 /out/data /data

ENV VITAWATT_LISTEN=0.0.0.0:8080 \
    VITAWATT_DATA_DIR=/data

USER 65532:65532
WORKDIR /
VOLUME ["/data"]
EXPOSE 8080

HEALTHCHECK --interval=10s --timeout=3s --start-period=5s --retries=3 \
    CMD ["/vitawatt", "healthcheck"]

ENTRYPOINT ["/vitawatt"]
CMD ["serve"]
