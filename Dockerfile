# SPDX-License-Identifier: BSD-3-Clause
# A release's own binary, for the architecture the image is built for, beside a QEMU: see README.md, "Container image".
# No command runs, so either architecture builds on the other.
FROM ghcr.io/sineferro/qemu-build:11.1.4-sineferro-2@sha256:09b79da37500a795b7d1a6c452b5ad960dda9951bbfc782a357bbe38eabef3e4
ARG TARGETARCH
ARG VERSION
LABEL org.opencontainers.image.title="tyto" \
      org.opencontainers.image.description="Simulate a server's BMC and its host, from data, with faults on demand" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.source="https://github.com/sineferro/tyto" \
      org.opencontainers.image.url="https://github.com/sineferro/tyto/releases"
COPY dist/LICENSES.txt /usr/share/doc/tyto/
COPY --chmod=0755 dist/tyto-linux-${TARGETARCH} /usr/local/bin/tyto
ENTRYPOINT ["tyto"]
