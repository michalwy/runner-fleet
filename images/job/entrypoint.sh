#!/bin/bash
# Starts the job's own Docker daemon, then the runner as an ordinary user. The runner takes its configuration from
# ACTIONS_RUNNER_INPUT_JITCONFIG.
set -uo pipefail

dockerd > /var/log/dockerd.log 2>&1 &
daemon=$!
until docker info > /dev/null 2>&1; do
  if ! kill -0 "$daemon" 2> /dev/null; then
    echo "runner-fleet: this job has no Docker, because its daemon did not start:"
    tail -n 5 /var/log/dockerd.log
    break
  fi
  sleep 0.2
done

cd /home/runner || exit 1
# exec, so that the polite stop (SIGINT) reaches the runner.
exec setpriv --reuid=runner --regid=runner --init-groups env HOME=/home/runner USER=runner LOGNAME=runner ./run.sh
