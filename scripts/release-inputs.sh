#!/bin/sh
# Compute the same fingerprint in Actions and in the Docker build context.
set -eu
export LC_ALL=C
{ find cmd config internal pkg -type f -name '*.go'; printf '%s\n' go.mod go.sum; } |
    sort | xargs sha256sum | sha256sum | cut -d' ' -f1
