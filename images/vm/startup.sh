#!/bin/bash
# Startup script of the VM that becomes the image. It leaves its result where build.sh looks for it.
set -uo pipefail
metadata=http://metadata.google.internal/computeMetadata/v1/instance
attribute() { curl -sf -H 'Metadata-Flavor: Google' "$metadata/attributes/$1"; }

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
result=$?
curl -sf -X PUT -H 'Metadata-Flavor: Google' --data "exit-$result" "$metadata/guest-attributes/runner-fleet/build"
