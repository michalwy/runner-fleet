# The container that one job runs in: GitHub's official runner with a Docker daemon of its own.
# It needs the Sysbox runtime. Without it the daemon does not start, and jobs that use Docker fail.
FROM ghcr.io/actions/actions-runner:2.339.1@sha256:c42d2486c3e48af611257202bf1616cceaa916d5b56d5a1c84a5a138d206e84f
USER root
# The official image has dockerd, but not the iptables that it needs. Without zstd, actions/cache does not share its entries with other
# runners. Ubuntu keeps only the newest version of a package, so these have no version here: they are as new as the image.
RUN apt-get update && apt-get install --yes --no-install-recommends iptables zstd && rm -rf /var/lib/apt/lists/*
# It has buildx, but not Compose.
COPY --from=docker.io/docker/compose-bin:v5.8.1@sha256:37ba7d58d1177e10aa5a1bd0053aab6b8c4e09f20f24f5f27b5684bd430164cb /docker-compose /usr/local/lib/docker/cli-plugins/docker-compose
# GitHub's command line, and the current LTS of Node.js, because some actions call npm before the job has installed its own.
# The runner's user may install global packages, as on GitHub's own machines.
RUN set -e; cd /tmp; \
  curl -sSfL -o gh.tar.gz https://github.com/cli/cli/releases/download/v2.108.0/gh_2.108.0_linux_amd64.tar.gz; \
  curl -sSfL -o node.tar.gz https://nodejs.org/dist/v26.15.1/node-v26.15.1-linux-x64.tar.gz; \
  echo "09e70fd99387e52be0194131aafbac111d3404970ccc0a936f77654bba5f691e  gh.tar.gz" | sha256sum --check; \
  echo "1866b4e5a0116e006cdffd40c32980429760613406df18fa5e8900efd0a662cd  node.tar.gz" | sha256sum --check; \
  tar --extract --gzip --file gh.tar.gz --strip-components 2 --directory /usr/local/bin --no-same-owner --wildcards '*/bin/gh'; \
  tar --extract --gzip --file node.tar.gz --strip-components 1 --directory /usr/local --no-same-owner --wildcards '*/bin' '*/lib'; \
  chown -R runner /usr/local/bin /usr/local/lib/node_modules; \
  rm gh.tar.gz node.tar.gz
# What Chromium needs from the system, by Playwright's own list. The browser itself comes with the job, in the version that it wants.
RUN apt-get update && npx --yes playwright@1.66.1 install-deps chromium && rm -rf /var/lib/apt/lists/* /root/.npm
COPY entrypoint.sh /usr/local/bin/runner-fleet-job
# The agent reads "Running job" from the output of the runner; its whole log would fill the disk.
ENV ACTIONS_RUNNER_PRINT_LOG_TO_STDOUT=
ENTRYPOINT ["/usr/local/bin/runner-fleet-job"]
