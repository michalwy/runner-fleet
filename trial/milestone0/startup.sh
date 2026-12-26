#!/bin/bash
# Startup script of the trial's VM. The agent starts first, so that its report shows how long the rest took.
set -euo pipefail
attribute() { curl -sf -H 'Metadata-Flavor: Google' "http://metadata.google.internal/computeMetadata/v1/instance/attributes/$1"; }

useradd --create-home runner
attribute agent > /opt/agent.py
python3 /opt/agent.py &

mkdir -p /opt/runner /srv/runners
curl -sSfL -o /tmp/runner.tar.gz "https://github.com/actions/runner/releases/download/v$(attribute runner-version)/actions-runner-linux-x64-$(attribute runner-version).tar.gz"
echo "$(attribute runner-sha256)  /tmp/runner.tar.gz" | sha256sum --check
tar -xzf /tmp/runner.tar.gz -C /opt/runner
# apt can be locked by the first boot's own updates.
for _ in 1 2 3 4 5 6; do /opt/runner/bin/installdependencies.sh && break; sleep 10; done
touch /opt/runner/.ready
wait
