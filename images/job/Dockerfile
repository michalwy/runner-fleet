# The container that one job runs in: GitHub's official runner with a Docker daemon of its own.
# It needs the Sysbox runtime. Without it the daemon does not start, and jobs that use Docker fail.
FROM ghcr.io/actions/actions-runner:2.339.1@sha256:c42d2486c3e48af611257202bf1616cceaa916d5b56d5a1c84a5a138d206e84f
USER root
# The official image has dockerd, but not the iptables that it needs.
RUN apt-get update && apt-get install --yes --no-install-recommends iptables && rm -rf /var/lib/apt/lists/*
COPY entrypoint.sh /usr/local/bin/runner-fleet-job
# The agent reads "Running job" from the output of the runner; its whole log would fill the disk.
ENV ACTIONS_RUNNER_PRINT_LOG_TO_STDOUT=
ENTRYPOINT ["/usr/local/bin/runner-fleet-job"]
