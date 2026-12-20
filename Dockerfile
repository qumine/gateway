# The static gateway binary for $TARGETPLATFORM, which the context holds
# at <os>/<arch>/gateway: make gateway-image builds it into bin/ for the
# Docker daemon's architecture, GoReleaser's dockers_v2 for each platform.
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
LABEL org.opencontainers.image.source="https://github.com/qumine/gateway"
ARG TARGETPLATFORM
COPY $TARGETPLATFORM/gateway /gateway
USER 65532:65532
EXPOSE 25565
ENTRYPOINT ["/gateway"]
