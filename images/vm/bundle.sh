#!/bin/bash
# Builds the bundle: everything that turns a plain Ubuntu 24.04 into a VM of the fleet, for a cloud where we have no image of our own. It
# needs Docker, and creates nothing in any cloud. Copy the directory into the bucket then: docs/verda.md.
#
# usage: bundle.sh <new directory>
set -euo pipefail
if [ $# -ne 1 ]; then
  sed -n '/^# usage/s/^# //p' "$0" >&2
  exit 2
fi
mkdir "$1"
out=$(realpath "$1")
cd "$(dirname "$0")/../.."
. images/vm/versions.sh
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir "$work/debs"

# In a container, because this machine may have some of the packages already. What a VM has already is not installed again.
docker run --rm --volume "$work/debs:/debs" --env "docker=$docker_version" --env "containerd=$containerd_version" \
  --env "owner=$(id -u):$(id -g)" ubuntu:24.04 bash -c '
  set -euo pipefail
  apt-get update
  apt-get install --yes --no-install-recommends ca-certificates curl
  curl -sSfL -o /etc/apt/keyrings/docker.asc https://download.docker.com/linux/ubuntu/gpg
  echo "deb [arch=amd64 signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/ubuntu noble stable" > /etc/apt/sources.list.d/docker.list
  apt-get update
  chown _apt /debs
  apt-get install --yes --no-install-recommends --download-only --option Dir::Cache::archives=/debs \
    "docker-ce=$docker" "docker-ce-cli=$docker" "containerd.io=$containerd" docker-buildx-plugin iptables jq rsync fuse3
  rm -rf /debs/partial /debs/lock
  chown -R "$owner" /debs
'
curl -sSfL -o "$work/debs/sysbox-ce.deb" \
  "https://github.com/nestybox/sysbox/releases/download/v$sysbox_version/sysbox-ce_$sysbox_version.linux_amd64.deb"
echo "$sysbox_sha256  $work/debs/sysbox-ce.deb" | sha256sum --check

docker run --rm --volume "$PWD:/src:ro" --volume "$work:/out" --workdir /src --env CGO_ENABLED=0 "$golang" \
  go build -buildvcs=false -trimpath -o /out/runner-fleet-agent ./cmd/runner-fleet-agent
install -m 0755 images/vm/bundle-install.sh "$work/install.sh"
install -m 0644 images/vm/runner-fleet-agent.service "$work"
tar --create --file "$out/tools.tar" --directory "$work" --owner 0 --group 0 .

docker build --tag runner-fleet-job images/job
docker save runner-fleet-job | zstd -T0 -10 --quiet -o "$out/job-image.tar.zst"
ls -l "$out"
