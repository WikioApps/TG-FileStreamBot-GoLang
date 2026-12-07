# syntax=docker/dockerfile:1
# BuildKit resolves main on each build, including builds with only a Dockerfile.
FROM scratch AS upstream
ADD https://github.com/WikioApps/TG-FileStreamBot-GoLang.git#main /src/

FROM alpine:3.22 AS download
WORKDIR /tmp
ARG TARGETARCH
ARG FSB_ARCH=${TARGETARCH}

# A normal repository build uses its own checkout. A reduced build context uses
# one complete tree from GitHub to select the corresponding release.
RUN --mount=type=bind,target=/checkout \
    --mount=type=bind,from=upstream,source=/src,target=/upstream \
    set -eu; \
    case "${FSB_ARCH}" in amd64|arm64) ;; *) exit 1 ;; esac; \
    tree=/checkout; \
    for input in cmd config internal pkg go.mod go.sum scripts/release-inputs.sh; do \
      if [ ! -e "/checkout/$input" ]; then tree=/upstream; break; fi; \
    done; \
    echo "Release source inputs: $tree"; \
    source_hash="$(cd "$tree" && sh scripts/release-inputs.sh)"; \
    base=https://github.com/WikioApps/TG-FileStreamBot-GoLang/releases/download/latest; \
    deadline=$(( $(date +%s) + 420 )); \
    until wget -q -T 6 -O checksums "${base}/fsb-checksums.txt?src=${source_hash}&t=$(date +%s)" && grep -Fxq "${source_hash}  source" checksums; do \
      if [ "$(date +%s)" -ge "$deadline" ]; then echo "Release for these sources is not ready. See the GitHub build." >&2; exit 1; fi; \
      sleep 5; \
    done; \
    grep "  fsb-linux-${FSB_ARCH}$" checksums > binary.sha256; \
    read -r binary_hash _ < binary.sha256; \
    wget -q -T 30 -O "fsb-linux-${FSB_ARCH}" "${base}/fsb-linux-${FSB_ARCH}?sha256=${binary_hash}"; \
    sha256sum -c binary.sha256; \
    chmod 0755 "fsb-linux-${FSB_ARCH}"; \
    mv "fsb-linux-${FSB_ARCH}" /usr/local/bin/fsb

FROM alpine:3.22
WORKDIR /tmp
ENV TMPDIR=/tmp GOMEMLIMIT=90MiB GOGC=50
COPY --from=download /usr/local/bin/fsb /usr/local/bin/fsb
EXPOSE 8080
CMD ["/usr/local/bin/fsb", "run"]
