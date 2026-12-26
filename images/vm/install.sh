#!/bin/bash
# Turns a fresh Ubuntu 24.04 into a VM of the fleet: Docker, Sysbox, the job image and the agent. Runs as root in a checkout of this
# repository. The agent starts with the next boot.
set -euo pipefail
cd "$(dirname "$0")/../.."

docker_version='5:29.10.2-1~ubuntu.24.04~noble'
containerd_version='2.4.3-1~ubuntu.24.04~noble'
sysbox_version=0.7.2
sysbox_sha256=50cde0e1124c2f028792ca66ab6b3949730ec38768dca1ef93d669802275ddd9
golang='golang:1.27.5@sha256:3e9fdd830830e9c6005d172aefd8a14aa1fd193c9975c6cb244b7810173f6d1a'

export DEBIAN_FRONTEND=noninteractive
apt-get update
apt-get install --yes --no-install-recommends ca-certificates curl iptables jq

install -d -m 0755 /etc/apt/keyrings
curl -sSfL -o /etc/apt/keyrings/docker.asc https://download.docker.com/linux/ubuntu/gpg
echo "deb [arch=amd64 signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/ubuntu noble stable" \
  > /etc/apt/sources.list.d/docker.list
apt-get update
apt-get install --yes --allow-downgrades --no-install-recommends \
  "docker-ce=$docker_version" "docker-ce-cli=$docker_version" "containerd.io=$containerd_version" docker-buildx-plugin

package="$(mktemp -d)/sysbox.deb"
curl -sSfL -o "$package" \
  "https://github.com/nestybox/sysbox/releases/download/v$sysbox_version/sysbox-ce_$sysbox_version.linux_amd64.deb"
echo "$sysbox_sha256  $package" | sha256sum --check
chmod -R a+rX "$(dirname "$package")"
apt-get install --yes "$package"
rm "$package"
# A part of Sysbox sometimes hangs when it starts, and starts at once at the next try.
for _ in 1 2 3; do systemctl start sysbox && break; done
systemctl is-active sysbox || { journalctl --no-pager --lines 50 --unit 'sysbox*'; exit 1; }

docker build --tag runner-fleet-job images/job
docker run --rm --volume "$PWD:/src:ro" --volume /usr/local/bin:/out --workdir /src --env CGO_ENABLED=0 "$golang" \
  go build -buildvcs=false -trimpath -o /out/runner-fleet-agent ./cmd/runner-fleet-agent
docker rmi "$golang" > /dev/null
docker builder prune --all --force > /dev/null

install -m 0755 images/vm/local-disk.sh /usr/local/sbin/runner-fleet-disk
install -m 0644 images/vm/runner-fleet-agent.service images/vm/runner-fleet-disk.service /etc/systemd/system/
systemctl enable runner-fleet-agent runner-fleet-disk

# A VM lives for hours, so updates come with the next image and not in the middle of a job.
systemctl mask --now apt-daily.timer apt-daily-upgrade.timer
apt-get clean
