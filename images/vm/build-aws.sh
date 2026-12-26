#!/bin/bash
# Builds the VM image (AMI) in your own AWS account. It creates one m7i.large for about 10 minutes, so it costs some cents, and then the
# storage of the image. The VM ends after an hour, whatever happens to this script.
#
# usage: build-aws.sh <region> <subnet id> [commit]     The commit must be pushed. Default: the one that is checked out.
set -euo pipefail
cd "$(dirname "$0")"
if [ $# -lt 2 ]; then
  sed -n '/^# usage/s/^# //p' "$(basename "$0")" >&2
  exit 2
fi
subnet=$2 commit=${3:-$(git rev-parse HEAD)}
export AWS_REGION=$1 AWS_DEFAULT_REGION=$1 AWS_PAGER='' AWS_DEFAULT_OUTPUT=text
repository=${RUNNER_FLEET_REPOSITORY:-https://github.com/michalwy/runner-fleet}
image=${RUNNER_FLEET_IMAGE:-runner-fleet}
name="runner-fleet-image-$(date -u +%Y%m%d-%H%M%S)"

vm=$(aws ec2 run-instances --query 'Instances[0].InstanceId' \
  --image-id resolve:ssm:/aws/service/canonical/ubuntu/server/24.04/stable/current/amd64/hvm/ebs-gp3/ami-id \
  --instance-type m7i.large --subnet-id "$subnet" --associate-public-ip-address --instance-initiated-shutdown-behavior terminate \
  --block-device-mappings 'DeviceName=/dev/sda1,Ebs={VolumeSize=20,VolumeType=gp3,DeleteOnTermination=true}' \
  --metadata-options HttpTokens=required,InstanceMetadataTags=enabled \
  --tag-specifications "ResourceType=instance,Tags=[{Key=Name,Value=$name},{Key=repository,Value=$repository},{Key=commit,Value=$commit}]" \
  --user-data file://startup.sh)
cleanup() { aws ec2 terminate-instances --instance-ids "$vm" > /dev/null || echo "look for the VM $name ($vm) yourself" >&2; }
trap cleanup EXIT

echo "installing, about 10 minutes"
console() { aws ec2 get-console-output --latest --instance-id "$vm" --query Output; }
result=
for _ in $(seq 100); do
  sleep 20
  # There is no output at the beginning.
  result=$(console 2> /dev/null | sed -n 's/.*runner-fleet-build: \(exit-[0-9]*\).*/\1/p' | tail -n 1) || result=
  [ -z "$result" ] || break
done
if [ "$result" != exit-0 ]; then
  echo "the installation failed (${result:-no result}); the end of its output:" >&2
  console | tail -n 50 >&2
  exit 1
fi

aws ec2 stop-instances --instance-ids "$vm" > /dev/null
aws ec2 wait instance-stopped --instance-ids "$vm"
ami=$(aws ec2 create-image --instance-id "$vm" --name "$name" --query ImageId --tag-specifications \
  "ResourceType=image,Tags=[{Key=runner-fleet-image,Value=$image},{Key=commit,Value=$commit}]" \
  "ResourceType=snapshot,Tags=[{Key=runner-fleet-image,Value=$image}]")
echo "saving $ami"
# One wait takes at most 10 minutes.
aws ec2 wait image-available --image-ids "$ami" || aws ec2 wait image-available --image-ids "$ami"
echo "done: the newest image in $AWS_REGION with the tag runner-fleet-image=$image is now $ami"
