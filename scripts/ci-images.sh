#!/usr/bin/env bash
# Keep the same local tags used by Dockerfiles and packaging scripts.
set -euo pipefail
for image in "$@"; do
  mirror="mirror.gcr.io/library/$image"
  if docker pull "$mirror"; then
    docker tag "$mirror" "$image"
  else
    docker pull "$image"
  fi
done
