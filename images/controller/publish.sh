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
  docker pull "$image:$present"
  built=$image:$present
else
  built=$image:$commit
  docker build --platform linux/amd64 --provenance=false --file images/controller/Dockerfile --tag "$built" \
    --label "org.opencontainers.image.revision=$commit" --label "org.opencontainers.image.source=$source" .
fi

for tag in "${missing[@]}"; do
  [ "$built" = "$image:$tag" ] || docker tag "$built" "$image:$tag"
  docker push "$image:$tag"
done
