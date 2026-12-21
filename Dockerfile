FROM cgr.dev/chainguard/static:latest@sha256:9616212efb30553fb3426d2ce6dc82ff0c0199b209052683a76401331b654b80
LABEL org.opencontainers.image.title="QuMine Gateway" \
      org.opencontainers.image.source="https://github.com/qumine/gateway" \
      org.opencontainers.image.url="https://gateway.qumine.io/" \
      org.opencontainers.image.vendor="QuMine" \
      org.opencontainers.image.authors="QuMine contributors"
ENV HOME=/home/nonroot

# Make and GoReleaser both stage static binaries at <os>/<arch>/gateway.
ARG TARGETPLATFORM
COPY --link --chmod=0555 $TARGETPLATFORM/gateway /gateway
USER 65532:65532
EXPOSE 25565
ENTRYPOINT ["/gateway"]
