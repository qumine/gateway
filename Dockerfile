# The trust bundle is architecture independent. Share it across both targets.
FROM --platform=$BUILDPLATFORM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab AS certs

FROM scratch
LABEL org.opencontainers.image.source="https://github.com/qumine/gateway"
ENV HOME=/home/nonroot SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt
COPY --link --from=certs --chmod=0444 /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt

# Make and GoReleaser both stage static binaries at <os>/<arch>/gateway.
ARG TARGETPLATFORM
COPY --link --chmod=0555 $TARGETPLATFORM/gateway /gateway
USER 65532:65532
EXPOSE 25565
ENTRYPOINT ["/gateway"]
