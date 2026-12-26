#!/bin/bash
# Puts what the Docker of the jobs writes on the local NVMe disk, on machine types that have one. Everything on that disk is lost, which
# is nothing: it is empty when the VM starts. Without one, or if this fails, the data is on the disk of the VM as before.
#
# usage: local-disk.sh [disk]     Default: the first local disk that Google or AWS has given to this VM.
set -euo pipefail
target=/var/lib/sysbox

local_disk() {
  udevadm settle --timeout 10 || true
  if [ -e /dev/disk/by-id/google-local-nvme-ssd-0 ]; then
    readlink --canonicalize /dev/disk/by-id/google-local-nvme-ssd-0
  else
    # Never by its number: the disk of the VM is an NVMe disk too, and which one comes first may change.
    lsblk --nodeps --noheadings --paths --output NAME,MODEL | sed -n 's/^\([^ ]*\) *Amazon EC2 NVMe Instance Storage *$/\1/p' | sort | head -n 1
  fi
}

disk=${1:-$(local_disk)}
if [ -z "$disk" ]; then
  echo "no local disk"
  exit
fi
mountpoint --quiet "$target" && exit
# A new disk needs no discard first, and nothing is reserved for root.
mkfs.ext4 -q -F -m 0 -E nodiscard "$disk"
mkdir -p "$target"
mount -o noatime "$disk" "$target"
echo "$target is on $disk, $(($(blockdev --getsize64 "$disk") >> 30)) GiB"
