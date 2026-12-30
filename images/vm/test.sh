#!/bin/bash
# Checks an installation of install.sh, without starting the agent: a job container under Sysbox has a Docker of its own, and root in
# it is nobody on the VM.
#
# usage: test.sh [bundle]     With bundle: an installation of bundle-install.sh.
set -euo pipefail
name=runner-fleet-image-test
cleanup() {
  docker rm --force "$name" > /dev/null || true
  systemctl stop runner-fleet-agent
  systemctl revert sysbox-fs runner-fleet-agent runner-fleet-disk || true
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

docker exec --user runner "$name" bash -c "$(cat "$(dirname "$0")/../job/test.sh")"

# Compose, as the user of the runner: one service waits for the health of another and finds it by name.
docker exec --interactive --user runner "$name" docker compose --project-name test --file - up --wait --quiet-pull << 'END'
services:
  web:
    image: docker.io/library/busybox:1.38
    command: sh -c 'mkdir /www && echo "the service answers" > /www/index.html && exec httpd -f -h /www'
    ports: ["8080:80"]
    healthcheck: { test: wget -q -O - http://localhost, interval: 1s }
  client:
    image: docker.io/library/busybox:1.38
    command: sh -c 'wget -q -O - http://web && exec sleep 600'
    init: true
    depends_on: { web: { condition: service_healthy } }
END
docker exec --user runner "$name" docker compose --project-name test logs client | grep "the service answers"
docker exec --user runner "$name" docker compose --project-name test down --timeout 1
# What the runner does for the service containers of a job: a network, a name and a port of the job itself.
docker exec --user runner "$name" docker network create services > /dev/null
docker exec --user runner "$name" docker run --detach --name web --network services --network-alias web --publish 8080:80 \
  docker.io/library/busybox:1.38 sh -c 'mkdir /www && echo "the service answers" > /www/index.html && exec httpd -f -h /www' > /dev/null
docker exec --user runner "$name" curl --silent --fail --retry 10 --retry-all-errors --retry-delay 1 http://localhost:8080
docker exec --user runner "$name" docker run --rm --network services docker.io/library/busybox:1.38 wget -q -O - http://web

docker image inspect --format 'the job image takes {{.Size}} bytes of the disk' runner-fleet-job

# How long the start of a job takes, as far as it is ours: from the order to Docker until the runner has started and ended again, because it
# has no configuration. Once with nothing in memory, as on a new VM, and once more.
echo 3 > /proc/sys/vm/drop_caches
for state in cold warm; do
  began=$(date +%s%N)
  docker run --name "$name-$state" --runtime sysbox-runc --memory 2g --entrypoint bash runner-fleet-job -c '
    echo "container $(date +%s%N)"
    dockerd > /var/log/dockerd.log 2>&1 & until docker info > /dev/null 2>&1; do sleep 0.05; done; echo "docker $(date +%s%N)"
    cd /home/runner && setpriv --reuid=runner --regid=runner --init-groups env HOME=/home/runner ./run.sh --version; echo "runner $(date +%s%N)"' |
    while read -r what at; do [[ $at =~ ^[0-9]{19}$ ]] && echo "$state: $what after $(((at - began) / 1000000)) ms"; done
  docker rm --force "$name-$state" > /dev/null
done

inside=$(docker exec "$name" id --user)
outside=$(ps -o uid= -p "$(docker inspect --format '{{.State.Pid}}' "$name")" | tr -d ' ')
echo "the user $inside in the job is $outside on the VM"
[ "$inside" = 0 ] && [ "$outside" != 0 ]

test -x /usr/local/bin/runner-fleet-agent
systemctl is-enabled runner-fleet-agent
# A VM from the bundle does nothing about local disks: that cloud has none. But its Docker is as new as that of a real VM, while GitHub's own one
# keeps the images elsewhere. So here each step of the reading in advance must find its files.
if [ "${1:-}" = bundle ]; then
  runner-fleet-agent -read-ahead | tee /tmp/ahead.log
  [ "$(jq --slurp 'length == 4 and all(.files > 0 and .mb > 0)' /tmp/ahead.log)" = true ]
  exit
fi
systemctl is-enabled runner-fleet-disk
systemctl is-enabled runner-fleet-ahead
systemd-analyze verify /etc/systemd/system/runner-fleet-ahead.service
# It runs only on machines of one maker. GitHub's own machines may be of that one or of another, so the condition is tried with two other names.
condition=$(sed -n '/^ConditionFirmware=/p' /etc/systemd/system/runner-fleet-ahead.service)
[ "$condition" = 'ConditionFirmware=smbios-field(sys_vendor = "Amazon EC2")' ]
systemd-analyze condition "${condition/Amazon EC2/$(cat /sys/class/dmi/id/sys_vendor)}"
if systemd-analyze condition "${condition/Amazon EC2/Nobody}"; then exit 1; fi
# A VM without a local disk keeps everything on its own one. Some of GitHub's machines have a local disk, so this shows the script none.
mkdir -p /tmp/no-local-disk
printf '#!/bin/sh\necho "/dev/nvme0n1 Amazon Elastic Block Store"\n' > /tmp/no-local-disk/lsblk
chmod +x /tmp/no-local-disk/lsblk
PATH=/tmp/no-local-disk:$PATH unshare --mount sh -c 'mount -t tmpfs none /dev/disk && /usr/local/sbin/runner-fleet-disk' | grep "no local disk"

# The start of a VM on which Sysbox hangs the first time. Something else takes the place of the agent, and a file the place of a local disk.
docker rm --force "$name" > /dev/null
systemctl stop docker.socket docker sysbox
mkdir -p /run/systemd/system/{sysbox-fs,runner-fleet-agent,runner-fleet-disk}.service.d
truncate --size 8G /var/tmp/local-disk
loop=$(losetup --find --show /var/tmp/local-disk)
cat > /run/systemd/system/runner-fleet-disk.service.d/test.conf << END
[Service]
ExecStart=
ExecStart=/usr/local/sbin/runner-fleet-disk $loop
END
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
systemctl start --no-block runner-fleet-disk runner-fleet-agent
for _ in $(seq 60); do
  systemctl is-active --quiet runner-fleet-agent && break
  sleep 1
done
test -e /run/hung-once
systemctl is-active runner-fleet-agent sysbox docker

# The data of a job's Docker is on the local disk, and the job works as before.
[ "$(findmnt --noheadings --output SOURCE /var/lib/sysbox)" = "$loop" ]
used() { df --output=used --block-size 1M /var/lib/sysbox | tail -n 1; }
before=$(used)
docker run --rm --runtime sysbox-runc --memory 2g --entrypoint bash runner-fleet-job -c '
  dockerd > /var/log/dockerd.log 2>&1 & until docker info > /dev/null 2>&1; do sleep 0.5; done
  docker run --rm docker.io/library/busybox:1.38 echo "Docker works on the local disk"
  dd if=/dev/zero of=/var/lib/docker/test bs=1M count=100 status=none && sync && sleep 5' &
sleep 1
most=$before
while kill -0 $! 2> /dev/null; do
  now=$(used)
  [ "$now" -le "$most" ] || most=$now
  sleep 1
done
wait $!
echo "the job used $((most - before)) MB of the local disk"
[ $((most - before)) -ge 100 ]
