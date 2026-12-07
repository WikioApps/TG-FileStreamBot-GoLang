# syntax=docker/dockerfile:1
FROM alpine:3.22 AS download
WORKDIR /tmp
ARG TARGETARCH
ARG FSB_ARCH=${TARGETARCH}

COPY cmd config internal /tmp/src/
RUN rm -rf /tmp/src

# The bind mount also tracks pkg, go.mod and go.sum. A main push can reach
# Deplexo before Actions updates latest. Never install last push's binary.
RUN --mount=type=bind,source=.,target=/source \
    set -eu; \
    case "${FSB_ARCH}" in amd64|arm64) ;; *) exit 1 ;; esac; \
    base=https://github.com/WikioApps/TG-FileStreamBot-GoLang/releases/download/latest; \
    source_hash="$(cd /source && sh scripts/release-inputs.sh)"; \
    deadline=$(( $(date +%s) + 420 )); \
    until wget -q -T 6 -O checksums "${base}/fsb-checksums.txt?src=${source_hash}&t=$(date +%s)" && grep -Fxq "${source_hash}  source" checksums; do \
      if [ "$(date +%s)" -ge "$deadline" ]; then echo "Release for these sources is not ready. See the GitHub build." >&2; exit 1; fi; \
      sleep 5; \
    done; \
    wget -q -T 30 -O "fsb-linux-${FSB_ARCH}" "${base}/fsb-linux-${FSB_ARCH}?src=${source_hash}"; \
    grep "  fsb-linux-${FSB_ARCH}$" checksums > binary.sha256; \
    sha256sum -c binary.sha256; \
    chmod 0755 "fsb-linux-${FSB_ARCH}"; \
    mv "fsb-linux-${FSB_ARCH}" /usr/local/bin/fsb

FROM alpine:3.22
WORKDIR /tmp
ENV TMPDIR=/tmp GOMEMLIMIT=90MiB GOGC=50
COPY --from=download /usr/local/bin/fsb /usr/local/bin/fsb
EXPOSE 8080
CMD ["/usr/local/bin/fsb", "run"]
