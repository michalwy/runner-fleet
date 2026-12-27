#!/usr/bin/env bash
# Publishes the controller image of one commit. CI runs it for every commit on main whose checks passed.
#   publish.sh <image> <version> <commit> <url of the repository>
# A tag is never moved: what is there already stays, also when CI runs the commit a second time.
set -euo pipefail

image=$1 version=$2 commit=$3 source=$4

# Whether the registry has the tag. An answer other than yes or no ends the script.
exists() {
  local answer
  if answer=$(docker buildx imagetools inspect "$image:$1" 2>&1); then return 0; fi
  case $answer in
    *"$image:$1: not found"*) return 1 ;;
  esac
  echo "cannot ask for $image:$1: $answer" >&2
  exit 1
}

present='' missing=()
for tag in "$version" "$commit"; do
  if exists "$tag"; then present=$tag; else missing+=("$tag"); fi
done
if [ ${#missing[@]} -eq 0 ]; then
  echo "$image:$version and :$commit are published already"
  exit 0
fi

# An earlier run that stopped halfway left one of the two tags: the other one gets the same image.
if [ -n "$present" ]; then
  docker buildx imagetools create --tag "$image:${missing[0]}" "$image:$present"
  exit
fi

# Docker's own builder cannot always build for two processors at once.
builder=runner-fleet-publish
trap 'docker buildx rm "$builder"' EXIT
docker buildx create --name "$builder" --driver docker-container --driver-opt "image=moby/buildkit:v0.35.2,network=host"
docker buildx build --builder "$builder" --platform linux/amd64,linux/arm64 --provenance=false --file images/controller/Dockerfile --push \
  --tag "$image:$commit" --tag "$image:$version" \
  --label "org.opencontainers.image.revision=$commit" --label "org.opencontainers.image.source=$source" .
