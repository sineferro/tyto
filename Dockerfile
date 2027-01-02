# SPDX-License-Identifier: BSD-3-Clause
# A release's own binary, for the architecture the image is built for, beside a QEMU: see README.md, "Container image".
# No command runs, so either architecture builds on the other.

# The certificates that TLS to others goes by, which the image of QEMU has not
FROM --platform=$BUILDPLATFORM golang:1.27.5-trixie@sha256:9e90ede802d84ae4c908cea5ebd9751386bd5c925d94e51c45b38844341e4e50 AS certs

FROM ghcr.io/sineferro/qemu-build:11.2.0-sineferro-6@sha256:99ba25c0e611857e7ba4fdbfbfea87b3ae1999e533b8cf129b6430ea92de99ff
ARG TARGETARCH
ARG VERSION
LABEL org.opencontainers.image.title="tyto" \
      org.opencontainers.image.description="Simulate a server's BMC and its host, from data, with faults on demand" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.source="https://github.com/sineferro/tyto" \
      org.opencontainers.image.url="https://github.com/sineferro/tyto/releases"
COPY --from=certs /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=certs /usr/share/doc/ca-certificates/copyright /usr/share/doc/ca-certificates/
COPY dist/LICENSES.txt /usr/share/doc/tyto/
COPY --chmod=0755 dist/tyto-linux-${TARGETARCH} /usr/local/bin/tyto
ENTRYPOINT ["tyto"]
