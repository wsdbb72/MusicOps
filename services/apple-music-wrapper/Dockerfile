# syntax=docker/dockerfile:1
# Optional Apple Music wrapper sidecar image. The service is a static Go
# binary (no Python runtime, no secrets baked into the image). It listens only
# on the container network; never publish port 18080 to the host or internet.
ARG VERSION=0.0.0-dev
ARG REVISION=unknown

FROM golang:1.26.3-bookworm AS build
ARG VERSION
WORKDIR /build
COPY native/core/go.mod native/core/go.sum ./native/core/
RUN cd native/core && go mod download
COPY native/core ./native/core
WORKDIR /build/native/core
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/apple-music-wrapper ./cmd/apple-music-wrapper

FROM debian:bookworm-slim AS runtime
ARG VERSION
ARG REVISION
LABEL org.opencontainers.image.title="MusicOps Apple Music wrapper" \
      org.opencontainers.image.source="https://github.com/wsdbb72/MusicOps" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${REVISION}"
ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates \
    && rm -rf /var/lib/apt/lists/* \
    && useradd --system --uid 10001 --create-home --home-dir /home/wrapper wrapper
COPY --from=build /out/apple-music-wrapper /opt/musicops/apple-music-wrapper
COPY services/apple-music-wrapper/entrypoint.sh /opt/musicops/entrypoint.sh
RUN chmod 0755 /opt/musicops/apple-music-wrapper /opt/musicops/entrypoint.sh
# 0.0.0.0 is safe only because compose exposes the service on the private
# Docker network without a published host port.
ENV MUSICOPS_WRAPPER_LISTEN=0.0.0.0:18080 \
    HOME=/home/wrapper
USER 10001:10001
WORKDIR /home/wrapper
EXPOSE 18080
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD ["/opt/musicops/apple-music-wrapper", "--healthcheck"]
ENTRYPOINT ["/opt/musicops/entrypoint.sh"]
