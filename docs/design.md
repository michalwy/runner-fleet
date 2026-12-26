# runner-fleet: design

Status: **draft**, nothing is built yet. Points marked *to verify* are assumptions that milestone 0 has to test.

## 1. What it is

An autoscaler for self-hosted GitHub Actions runners. It creates cloud VMs when jobs wait, runs **several jobs side by
side on one VM**, keeps a VM while there is work for it, and deletes it when there is none.

It is for a person or a small team with private repositories whose CI is bursty: nothing for hours, then thirty jobs at
once. Hosted runners are billed per job minute. A cloud VM billed by the second is cheaper, above all a Spot VM, but only
if it is shared, reused and reliably deleted.

### Goals

1. Scale to zero. No job, no VM, no cost except the controller, which is one small container.
2. Pack jobs on VMs and reuse a VM for the next job instead of starting a new one.
3. Spot VMs by default, with lost jobs run again automatically. Ordinary VMs for the jobs that must not be interrupted.
4. A hard limit on cost: a maximum number of VMs, and no VM that outlives the controller unnoticed.
5. Nothing listens on the internet. No webhooks, no open port on the VMs.
6. Works for repositories of a **personal account**, where every runner belongs to one repository.

### Not goals

- Public repositories. Anyone could run code on the VMs through a pull request. The controller refuses them.
- Kubernetes as the place where jobs run ([ARC](https://github.com/actions/actions-runner-controller) does that), Windows, macOS, GPUs.
- Isolation between parties that do not trust each other. Jobs on one VM share a kernel (section 7).
- Its own caches. `actions/cache` and registry caches keep working.

### Existing tools

We looked in December 2026 and found none that packs jobs on Google Cloud VMs and repeats jobs lost to Spot.

| Tool | What is missing for these goals |
|---|---|
| [GARM](https://github.com/cloudbase/garm) | One VM per runner; limits per pool, not across repositories; its Google provider documents no Spot option |
| [ARC](https://github.com/actions/actions-runner-controller) | Needs a Kubernetes cluster that scales its nodes to zero |
| [terraform-aws-github-runners](https://github.com/cloudandthings/terraform-aws-github-runners) | Several runners per VM, but AWS only |
| [runscaler](https://pkg.go.dev/github.com/ysya/runscaler) | Containers on machines that already exist |

## 2. Overview

```
GitHub ◄── long poll per scale set: "3 jobs wait" ──  controller (one container, holds all keys)
       ── one-job runner configuration ──────────►      │        ▲
          ▲                                             │ orders │ reports     through the cloud's API,
          │                                             ▼        │             never a direct connection
          │                                     ┌─ VM ───────────────────────────────┐
          └── each runner fetches its job ──────│ agent ─ starts ─► job container 1  │
                                                │                   job container 2  │
                                                └────────────────────────────────────┘
```

| Part | Task | Holds |
|---|---|---|
| **Controller** | Learns the demand from GitHub, decides, creates and deletes VMs, creates runners, repeats lost jobs | GitHub App key, cloud identity |
| **Agent** | Small program on every VM: starts and removes job containers, reports free slots | Nothing but the one-job configurations it is given |
| **Job image** | The container a job runs in: the official runner plus its own Docker daemon | Nothing |
| **VM image** | Ubuntu with Docker, Sysbox, the agent and the job image already on it | Nothing |

Language: **Go**. GitHub's own client for scale sets is Go, and the controller and the agent become one static binary each.

## 3. How jobs arrive: scale sets

GitHub hands jobs only to runners that are registered; it does not create machines. We use
[runner scale sets](https://github.com/actions/scaleset), the interface behind ARC:

- The controller keeps one long poll open per scale set. GitHub answers with statistics; `TotalAssignedJobs` is the number
  of runners that scale set needs. Scaling uses this number only, because job messages can be truncated.
- For each missing runner the controller asks for a just-in-time configuration: good for one job, then the runner is gone.
- The name of the scale set is the label in `runs-on`. **One scale set per repository and profile** (section 5), e.g.
  `fleet` and `fleet-release` in each repository.
- GitHub decides which waiting job of the scale set a free runner gets. The controller decides how many runners exist and where.

The client is a public preview, so it stays behind our own interface (`internal/github`). The fallback, asking the REST API
which jobs wait, is known to work.

*To verify:* GitHub withdraws a job that no runner picks up in time and assigns it again, up to three times. A VM needs
about a minute until its first runner is online. If that is too long, the controller reports a capacity that keeps the job
unassigned until the VM is ready.

## 4. Decisions: the policy

The policy is **one pure function**: state and time in, a list of actions out. No network, no clock of its own. The same
function runs in production, in tests and in the simulator (section 9).

On every change, and at least every 15 seconds:

1. **Place.** While jobs lack a runner and a slot is free, start a runner on the **fullest** VM that still has room, so that
   the others can empty and go.
2. **Create.** If waiting jobs exceed the free slots plus the slots of VMs that are starting, create VMs, up to `max_vms`.
3. **Share.** If there are more jobs than slots, the repository with the higher `priority` goes first, then the one that has
   waited longest.
4. **Drain.** A VM older than `max_age` gets no new job.
5. **Delete.** A VM without a job for `idle_timeout` is deleted. It is not stopped: a stopped VM started no faster in our
   test, and its disk costs money.

**Slots, not CPUs, in the first version.** A profile says how many jobs fit on its VM. Each job has a memory limit and may
use all CPUs that are free.

### Where to create a VM

A profile lists candidates in order: machine type, zone, Spot or ordinary. If the cloud has no capacity, the next one is
tried and the failed one is left alone for some minutes.

### Lost Spot VMs

1. The cloud takes the VM back with short notice. The agent reports it if there is time; otherwise the controller sees that
   the VM is gone.
2. The controller knows which runner, and so which job, was on it. It waits for the workflow run to finish, because GitHub
   does not repeat single jobs of a run that is still going (*to verify*), and then asks for **that job** to be run again.
3. After two losses of the same job, the next VM of the profile is an ordinary one. After `max_retries` it gives up and says so.
4. A job that failed on a VM that stayed is a real failure and is **never** repeated.

Repeating a job also repeats the jobs that depend on it. That is right for tests and wrong for a job that publishes
something halfway. Such jobs belong in a profile without Spot.

### Never forget a VM

- Every VM carries the fleet's label. The cloud's list is the truth: the controller keeps no database, and rebuilds its
  state from the cloud and from GitHub after a restart.
- Every VM is created with a maximum run time after which **the cloud itself** deletes it, whatever happened to us.
- An agent without a job and without a sign of the controller for 30 minutes shuts its VM down.

## 5. Configuration

One YAML file, read at the start and checked completely before anything is done. Secrets are never in it, only the paths of
their files.

```yaml
fleet: example
github:
  app_id: 123456
  private_key_file: /run/secrets/github-app.pem
provider:
  google: { project: my-ci-project, network: ci }
limits:
  max_vms: 8
  max_vm_hours_per_day: 100    # above it: no new VM, and a metric to alert on
profiles:
  fleet:
    slots: 2
    job_memory: 6g
    idle_timeout: 5m
    max_age: 12h
    max_retries: 3
    vms:                       # tried in this order
      - { type: n4d-standard-4, zone: europe-west1-b, spot: true }
      - { type: n4d-standard-4, zone: europe-west1-c, spot: true }
      - { type: n4d-standard-4, zone: europe-west1-b, spot: false }
  fleet-release:
    slots: 1
    job_memory: 12g
    idle_timeout: 2m
    vms:
      - { type: n4d-standard-4, zone: europe-west1-b, spot: false }
repositories:
  - { name: example/app, profiles: [fleet, fleet-release], priority: 10 }
  - { name: example/api, profiles: [fleet] }
```

Profiles do not share VMs in the first version. That is simple and safe, and costs a little packing.

## 6. Controller and VM without a connection

Neither side opens a port to the other. They leave messages in a place that the cloud provides. At Google that is the VM's
metadata:

- **Orders:** the controller writes the wanted slots, with their one-job configurations, into the VM's metadata. The agent
  waits for changes at the metadata server.
- **Reports:** the agent writes its state (ready, slot free, slot broken, being taken back) into the guest attributes, which
  the controller reads through the API. Google allows only about 10 of these calls per minute and VM, so the agent writes on
  changes, joined together, and not as a heartbeat.

*To verify:* the delay of both directions (target under 5 seconds) and the size limits.

This belongs to the provider, so the core sees only this:

```go
type Provider interface {
    Create(ctx context.Context, spec VMSpec) (VM, error) // ErrNoCapacity: try the next candidate
    Delete(ctx context.Context, id string) error
    List(ctx context.Context) ([]VM, error)              // everything with the fleet's label
    Send(ctx context.Context, id string, orders Orders) error
    Reports(ctx context.Context, id string) (Report, error)
}
```

A cloud without such a mailbox can use an object store or let the agent call the controller. That is decided with the
second provider.

## 7. Security

**Who is trusted:** the people who can push to the configured private repositories, and, less, the packages their jobs install.

- **The controller holds the only valuable keys.** Creating runners in a repository of a personal account needs the permission
  *Administration: write*, which can also change or delete that repository. Repeating jobs needs *Actions: write*. The GitHub App
  is therefore installed only on the repositories of the fleet, and the controller runs away from the job VMs.
- **VMs have no cloud identity** (no service account) and accept no inbound connections.
- **Each job has its own container and its own Docker daemon** under [Sysbox](https://github.com/nestybox/sysbox): root in the
  job is an ordinary user on the VM. No privileged container, no Docker socket of the VM.
- **Jobs reach the internet only:** not the VM, not other jobs, not private networks, **not the metadata server**, where the
  one-job configurations of their neighbours are.
- **What stays:** one kernel for all jobs of a VM, and VMs are reused. A kernel exploit in one job can reach the jobs beside it and
  after it. Whoever does not accept that sets `slots: 1` and `reuse: false`, which gives one fresh VM per job. Jobs with
  production keys should run in such a profile or elsewhere.
- **Public repositories are refused** at the start and checked again every hour. If one becomes public, its scale sets are paused.

## 8. Operation

- **Metrics** for Prometheus: waiting and running jobs per repository and profile, waiting time, VMs by state, VM hours, slots
  used, jobs lost and repeated, errors by kind, time since GitHub and the cloud last answered.
- **Log:** one JSON line per decision, with its reason ("create: 3 jobs, 1 free slot").
- **Status page:** read-only, on the internal port: queue, VMs, what runs where, links to the jobs.
- **MCP server:** read-only, on the same internal port, from the same data as the status page, so that an AI assistant can
  answer why a job waits or how many VMs run. It has no tool that changes anything.
- **Dry run:** `--dry-run` decides and logs, and changes nothing.
- **Update:** replace the controller at any time. Running jobs go on, because the VMs do not need it.
- **If it fails**, jobs wait at GitHub. The way back is the label: `runs-on: ${{ vars.CI_RUNNER || 'ubuntu-24.04' }}`. Jobs that
  already wait have to be started again.

## 9. Tests

| What | How |
|---|---|
| Policy | Table tests and random sequences: never above `max_vms`, no VM with a job is deleted, every waiting job gets a runner in the end, no VM lives forever |
| Controller | Against a pretended GitHub and a pretended cloud that can be slow, fail, have no capacity and take VMs back; also restarts at every step |
| Agent, isolation | On the CI machine itself: start jobs, and prove what a job can **not** reach |
| Simulator | `runner-fleet simulate`: replays a list of real jobs through the policy and prints cost, waiting time and VM hours for different settings |
| Real cloud | Never in CI, because it costs money. A script for one manual run before a release |

## 10. What we measured

One real test suite (integration tests with a database, browser tests, static checks), 2 vCPUs and 4 GB per job, Google Cloud,
December 2026. Time against a hosted runner with 2 vCPUs. **One VM per row**, so differences below 10 % mean nothing.

| VM | Jobs at once | Time per job |
|---|---|---|
| n4d-standard-2 | 1 | 1.09 |
| n4d-standard-4 | 1 / 2 | 0.99 / 1.15 |
| c2d-standard-2 | 1 | 1.32 |
| c2d-standard-4 | 1 / 2 | 1.12 / 1.36 |
| n4-standard-4 | 1 / 2 | 1.36 / 1.49 |
| n4-standard-8 | 1 / 4 | 1.19 / 1.50 |

- From the request until the VM answered: 30 to 45 seconds. A stopped VM was not faster.
- Every job ran within a limit of 4 GB of memory, none was killed for it.
- How often Spot VMs are taken back, and their price, differ a lot between machine types and from week to week. That is why the
  candidates are configuration and not code.

## 11. Milestones

Each one ends with something that can be shown.

0. **Try the assumptions.** A throwaway program and one VM: the scale set client with a repository of a personal account, how long GitHub
   waits for a runner, the delay of the mailbox, repeating one job. The result goes into this document.
1. **Smallest useful version.** One repository, one profile, Google, Spot or not: scale up from zero, pack, reuse, delete, limits,
   restart. Policy tests and simulator. *Done when* a real repository has used it for a week without a VM left behind.
2. **Losses and releases.** Repeating lost jobs, falling back to other candidates, several profiles, isolation tests.
3. **Several repositories.** Sharing, priorities, metrics, status page, MCP server, documentation for others, first tagged release.
4. **Later, only if somebody needs it:** a second cloud, arm64, sizes per job instead of slots, VMs shared by profiles.

## 12. Open questions

1. Does the scale set client stay stable enough, or does milestone 1 start with the REST fallback?
2. Does Sysbox run everything that real workflows do, on the newest Ubuntu it supports?
3. How does somebody else get the VM image: a build script for their own project (planned), or a public image?
