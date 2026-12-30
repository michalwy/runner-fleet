# runner-fleet

Autoscaler for self-hosted GitHub Actions runners: cloud VMs on demand, several jobs per VM, scale to zero. For private repositories, on
Google Cloud, AWS or Verda, without Kubernetes.

**New.** The first real jobs run on real VMs since December 2026, so there is little experience yet. Most of what can go wrong has
only been tested against a pretended GitHub and a pretended Google Cloud, AWS and Verda were tried only once so far. There is no
release yet: you take the image of a commit on `main`, or build it yourself ([setup](docs/setup.md#4-controller)).

- **Pays off for many short jobs.** A VM takes several jobs at once and stays for the next ones, so not every job waits for a VM to start.
- **Nothing runs when nothing waits.** An idle VM goes after some minutes. Whatever the demand is, there are never more VMs at once
  than you allow, and above the VM hours that you allow for a day no new one starts.
- **Spot VMs with a way out.** You list machine types and zones in order, and the next one is tried when one is not to be had.
  Similar ones can share a place in the order, and each new VM is one of them at random.
- **A job that is lost with a Spot VM starts again**, and a job that failed by itself does not.
- **Every job has a container and a Docker daemon of its own**, under [Sysbox](https://github.com/nestybox/sysbox), so `docker build`,
  Compose and service containers work. It finds some tools that jobs expect from GitHub's own machines, such as `gh` and Node.js.
- **One small program, one file of settings.** It needs no open port, no webhook and no database (one can keep [statistics](docs/statistics.md) of more than a day), and running jobs do not notice when
  it restarts.

It serves several repositories, which share the VMs and the limits. It is **not** for public repositories, where strangers could run code
on your VMs, and it refuses them.

## Start here

1. [Dry run](docs/dry-run.md): follow your real jobs and see what the fleet would do, without a VM and without changing anything.
2. [Setting up a fleet](docs/setup.md), and what is missing.
3. [Every setting](config.example.yaml).

## More

- [A fleet at AWS](docs/aws.md) or [at Verda](docs/verda.md), alone or together with Google
- [Watching it](docs/watching.md): status page, metrics for Prometheus, MCP server for AI assistants
- [Jobs outside the fleet](docs/elsewhere.md): those on GitHub's own runners and at other providers, next to those of the fleet
- [Sending jobs where there is room](docs/route.md): free minutes of GitHub and other providers first, within limits, and then the fleet
- [Variants](docs/variants.md): a cheap fleet and a fast one, and a switch between them
- [Choosing VMs by their cost](docs/cost.md): the best kind of VM at the prices of now
- [Changing settings](docs/settings.md) while the fleet runs
- [Simulator](docs/simulate.md): what other settings would have cost with your jobs of last month
- [Design](docs/design.md): how it works and why, what was measured, and what is safe about it

License: [Apache-2.0](LICENSE).
