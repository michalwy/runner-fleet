#!/bin/bash
# Checks an installation of install.sh, without starting the agent: a job container under Sysbox has a Docker of its own, and root in
# it is nobody on the VM.
set -euo pipefail
name=runner-fleet-image-test
cleanup() {
  docker rm --force "$name" > /dev/null || true
  systemctl stop runner-fleet-agent
  systemctl revert sysbox-fs runner-fleet-agent
}
trap cleanup EXIT

# The runner itself ends at once without a real configuration, so a shell takes its place.
docker run --detach --name "$name" --runtime sysbox-runc --memory 2g --entrypoint bash runner-fleet-job \
  -c 'dockerd > /var/log/dockerd.log 2>&1 & exec sleep 600'
for _ in $(seq 60); do
  docker exec "$name" docker info > /dev/null 2>&1 && break
  sleep 1
done
docker exec "$name" docker run --rm docker.io/library/busybox:1.38 echo "Docker works in the job" ||
  { docker exec "$name" tail -n 40 /var/log/dockerd.log; exit 1; }

inside=$(docker exec "$name" id --user)
outside=$(ps -o uid= -p "$(docker inspect --format '{{.State.Pid}}' "$name")" | tr -d ' ')
echo "the user $inside in the job is $outside on the VM"
[ "$inside" = 0 ] && [ "$outside" != 0 ]

test -x /usr/local/bin/runner-fleet-agent
systemctl is-enabled runner-fleet-agent

# The start of a VM on which Sysbox hangs the first time. Something else takes the place of the agent.
docker rm --force "$name" > /dev/null
systemctl stop docker.socket docker sysbox
mkdir -p /run/systemd/system/sysbox-fs.service.d /run/systemd/system/runner-fleet-agent.service.d
cat > /run/systemd/system/sysbox-fs.service.d/test.conf << 'END'
[Service]
ExecStart=
ExecStart=/bin/sh -c 'test -e /run/hung-once && exec /usr/bin/sysbox-fs; touch /run/hung-once; exec sleep 60'
END
cat > /run/systemd/system/runner-fleet-agent.service.d/test.conf << 'END'
[Service]
ExecStart=
ExecStart=/bin/sleep infinity
END
systemctl daemon-reload
systemctl start --no-block runner-fleet-agent
for _ in $(seq 60); do
  systemctl is-active --quiet runner-fleet-agent && break
  sleep 1
done
test -e /run/hung-once
systemctl is-active runner-fleet-agent sysbox docker
