#!/bin/bash
# Startup script of the VM that becomes the image, at Google and at AWS. It leaves its result where build.sh or build-aws.sh looks for it.
set -uo pipefail

if [ "$(cat /sys/class/dmi/id/sys_vendor)" = 'Amazon EC2' ]; then
  metadata=http://169.254.169.254/latest
  attribute() {
    local token
    token=$(curl -sSf -X PUT -H 'X-aws-ec2-metadata-token-ttl-seconds: 60' "$metadata/api/token") &&
      curl -sSf -H "X-aws-ec2-metadata-token: $token" "$metadata/meta-data/tags/instance/$1"
  }
  # Without a role this VM can write nowhere else. AWS shows it as the output of the console.
  report() { echo "runner-fleet-build: $1" > /dev/console; }
  shutdown -P +60 # and that deletes the VM, whatever happens to build-aws.sh
else
  metadata=http://metadata.google.internal/computeMetadata/v1/instance
  attribute() { curl -sf -H 'Metadata-Flavor: Google' "$metadata/attributes/$1"; }
  report() { curl -sf -X PUT -H 'Metadata-Flavor: Google' --data "$1" "$metadata/guest-attributes/runner-fleet/build"; }
fi

build() {
  set -euo pipefail
  apt-get update && apt-get install --yes --no-install-recommends git
  git clone --quiet "$(attribute repository)" /tmp/runner-fleet
  git -C /tmp/runner-fleet checkout --quiet "$(attribute commit)"
  /tmp/runner-fleet/images/vm/install.sh
  # What must not be the same on every VM.
  rm -rf /tmp/runner-fleet /etc/ssh/ssh_host_*
  truncate --size 0 /etc/machine-id
  sync
}

(build)
report "exit-$?"
