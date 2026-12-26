#!/bin/bash
# Builds the VM image in your own Google project. It creates one e2-standard-2 for about 10 minutes, so it costs some cents, and then
# the storage of the image. Google deletes the VM after an hour, whatever happens to this script.
#
# usage: build.sh <project> <zone> <subnet> [commit]     The commit must be pushed. Default: the one that is checked out.
set -euo pipefail
cd "$(dirname "$0")"
if [ $# -lt 3 ]; then
  sed -n '/^# usage/s/^# //p' "$(basename "$0")" >&2
  exit 2
fi
project=$1 zone=$2 subnet=$3 commit=${4:-$(git rev-parse HEAD)}
repository=${RUNNER_FLEET_REPOSITORY:-https://github.com/michalwy/runner-fleet}
name="runner-fleet-image-$(date -u +%Y%m%d-%H%M%S)"
here=(--project "$project" --zone "$zone" --quiet)

cleanup() { gcloud compute instances delete "$name" "${here[@]}" || echo "look for the VM $name yourself" >&2; }
trap cleanup EXIT

gcloud compute instances create "$name" "${here[@]}" \
  --machine-type e2-standard-2 --subnet "$subnet" --no-service-account --no-scopes \
  --image-project ubuntu-os-cloud --image-family ubuntu-2404-lts-amd64 --boot-disk-size 20GB --boot-disk-type pd-balanced \
  --max-run-duration 1h --instance-termination-action DELETE \
  --metadata "enable-guest-attributes=TRUE,block-project-ssh-keys=TRUE,repository=$repository,commit=$commit" \
  --metadata-from-file startup-script=startup.sh

echo "installing, about 10 minutes"
result=
for _ in $(seq 100); do
  sleep 20
  # It fails while there is no result.
  result=$(gcloud compute instances get-guest-attributes "$name" "${here[@]}" \
    --query-path runner-fleet/build --format 'value(value)' 2> /dev/null) || result=
  [ -z "$result" ] || break
done
if [ "$result" != exit-0 ]; then
  echo "the installation failed (${result:-no result}); the end of its output:" >&2
  gcloud compute instances get-serial-port-output "$name" "${here[@]}" | tail -n 50 >&2
  exit 1
fi

gcloud compute instances stop "$name" "${here[@]}"
gcloud compute images create "$name" --project "$project" --family runner-fleet --source-disk "$name" --source-disk-zone "$zone" \
  --labels "commit=${commit:0:40}"
echo "done: projects/$project/global/images/family/runner-fleet is now $name"
