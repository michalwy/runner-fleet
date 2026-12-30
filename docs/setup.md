# Setting up a fleet

**New.** The first real jobs run on real VMs since December 2026; most of what can go wrong has only been tested against a pretended
GitHub and a pretended Google Cloud. Read [what is missing](#what-is-missing) first.

This page describes a fleet at Google. For another cloud, instead or in addition, read [A fleet at AWS](aws.md) or [at Verda](verda.md) in place of sections 1 and 2.

You need one or more **private** repositories, a Google Cloud project, and a place where one small container runs all the time. That place
needs no open port.

To see first what a fleet would do with your jobs, start with a [dry run](dry-run.md). It needs only the GitHub App with less
permissions, and no cloud.

## 1. Google Cloud

Take a project for this alone: the controller may delete VMs in it.

- A custom network with one subnet, in the region of your VMs. **Create no firewall rule that allows incoming connections.** The VMs
  have public addresses, because they reach the internet through them.
- A service account for the controller, with a custom role of these permissions:

  ```
  compute.instances.create          compute.instances.setMetadata         compute.disks.create
  compute.instances.delete          compute.instances.setLabels           compute.disks.setLabels
  compute.instances.get             compute.instances.getGuestAttributes  compute.images.useReadOnly
  compute.instances.list            compute.subnetworks.use               compute.zoneOperations.get
                                    compute.subnetworks.useExternalIp     compute.zoneOperations.list
  ```

  With the last one the controller learns after a restart which VMs there were before. Without it, jobs that were lost with a Spot VM around
  a restart are not repeated, and the VM hours of the day are only guessed: no new VM for 10 minutes after each start, and then
  only about as many as the daily limit allows on average, until the controller has run for a day.

  One more is optional: `compute.advice.capacityHistory`, for prices, if you let the fleet [choose VMs by their cost](cost.md).

  The VMs themselves have no service account.
- A quota that fits `max_vms`, and a budget alert. The limits of runner-fleet do not replace it.

## 2. VM image

`images/vm/build.sh <project> <zone> <subnet>` builds the image `runner-fleet` in your project, with your own `gcloud` account. It
creates one VM for some minutes, which costs some cents. The storage of the image costs a little every month.

Build it again now and then: a VM installs no updates by itself, and GitHub refuses runners that are too old.

A job finds GitHub's plain runner image with `git`, `curl`, `jq`, `unzip`, `sudo` without a password, and Docker with buildx, and in
addition Compose, `gh`, `zstd` (which `actions/cache` needs to share its entries with GitHub's own machines), the current LTS of Node.js
with npm, and the system libraries and fonts of Chromium. All of it takes about 1.9 GB of the VM's disk. GitHub's own machines have much
more. What is missing, a job can install, or you add it to `images/job/Dockerfile` in a fork and set `RUNNER_FLEET_REPOSITORY` for
`build.sh`.

## 3. GitHub App

Create a GitHub App without a webhook and install it **only for the repositories of the fleet**. Repository permissions:

- *Administration: read and write*, to register runners. It is a powerful permission, so keep the key away from the job VMs.
- *Actions: read and write*, to repeat lost jobs. Without it everything else works, and the log says which runs have lost jobs.
- *Metadata: read*.

Save a private key as a file for the controller.

To see the jobs of other repositories too, take [a second App that only reads](elsewhere.md#other-repositories).

## 4. Controller

Every commit on `main` that passed CI is published as `ghcr.io/michalwy/runner-fleet`, for linux/amd64 only, with two tags:
`0.0.<number of the CI run>`, which grows with time, and the full commit SHA. A published tag is never moved. These are not releases:
whoever follows the newest one gets every change without a further check. The VM image is not published; you build it (section 2), and it
has to fit the controller.

Copy [`config.example.yaml`](../config.example.yaml) and change it. Then:

```bash
docker pull ghcr.io/michalwy/runner-fleet:<tag>
docker tag ghcr.io/michalwy/runner-fleet:<tag> runner-fleet
# or build it yourself: docker build --file images/controller/Dockerfile --tag runner-fleet .
docker run --rm --volume "$PWD/runner-fleet.yaml:/etc/runner-fleet/runner-fleet.yaml:ro" runner-fleet \
  check -config /etc/runner-fleet/runner-fleet.yaml
docker run --detach --name runner-fleet --restart always \
  --volume "$PWD/runner-fleet.yaml:/etc/runner-fleet/runner-fleet.yaml:ro" \
  --volume "$PWD/github-app.pem:/run/secrets/github-app.pem:ro" \
  --volume "$PWD/google.json:/run/secrets/google.json:ro" --env GOOGLE_APPLICATION_CREDENTIALS=/run/secrets/google.json \
  runner-fleet
```

The user of the container (65532) must be able to read the files. Two ways need no key of Google:

- Where the container runs at Google, leave out `google.json` and give the machine the service account.
- Elsewhere, `google.json` can be the configuration of a
  [workload identity federation](https://docs.cloud.google.com/iam/docs/workload-identity-federation), of the type `external_account`.
  The controller then exchanges another identity, for example the token of a Kubernetes service account, for short-lived ones of
  Google. Mount the file with that identity too; it may be replaced while the controller runs.

The VMs of a profile may be in several regions. Each region needs a subnet with the name in `provider.google.subnet`. Google keeps the
image in one place, near the zone in which it was built. Build it near the VMs that are tried first (or choose with
`gcloud compute images create --storage-location`), and look at the first bills for the transfer of the image to other regions.

- **It must start again when it ends**, as `--restart always` does. It ends with an error when something is wrong at the start or when
  another controller took over.
- Stop it with SIGTERM. Running jobs go on, and the next controller takes over.
- Only one controller for each fleet. A second one waits.

### Update

**The configuration, the VM image and the permissions that you have keep working** with a new version. New fields are optional
([what is promised](design.md#earlier-versions)). Going back is different: an older version refuses fields that it does not know, so update the controller
before you add new fields, and take them out before you go back.

Start the new controller first and stop the old one when the new one answers on `/healthz`. This is safe: the new one waits and changes nothing until
the old one has given its sessions with GitHub back. Then it takes over, within about 25 seconds. Until then its status page works but says that
it decides nothing.

In Kubernetes that is a Deployment with one replica, a readiness probe on `/healthz`, and

```yaml
strategy:
  type: RollingUpdate
  rollingUpdate: { maxSurge: 1, maxUnavailable: 0 }
```

With `Recreate` it works too, but nobody answers while the new pod starts.

## 5. Several repositories

Every repository in the configuration names the profiles that its jobs may use. All of them share the VMs of a profile and the limits.

- When there are not enough slots, the repository with the higher `priority` goes first, and then the one that has waited longest. A
  repository with a low priority waits as long as the others have enough jobs.
- To add a repository, install the GitHub App for it, add it to the configuration and start the controller again. Running jobs go on.
- If one repository does not work, for example because it is public or the App is not installed, the log says so, and the others go on.
  After a start they may wait up to 4 minutes for it.
- Profiles do not share VMs. At `max_vms`, a profile that needs a VM gets one from another profile when the jobs there are done. So
  `max_vms` should be at least the number of profiles, better twice as much.

## 6. Several kinds of VMs

A profile can have several variants, for example cheap VMs and fast ones, and you switch between them on the status page:
[Variants](variants.md).

The VMs of one list can also have different sizes. Then say for each how many jobs it runs at once, and if needed how much memory each of them gets:

```yaml
    slots: 2                     # for every VM that says nothing else
    job_memory: 6g
    docker_memory: 4g
    vms:
      - { type: n4d-standard-4, zone: europe-west1-b, spot: true, disk_type: hyperdisk-balanced }
      - { type: n4d-standard-8, zone: europe-west1-b, spot: true, disk_type: hyperdisk-balanced, slots: 5 }
      - { type: c4d-standard-8-lssd, zone: europe-west1-b, spot: true, disk_type: hyperdisk-balanced, slots: 4, docker_memory: 0m }    # on its local disk
```

- `slots` times `job_memory` should fit into the memory of the machine, with about 1 GB left for the system. Nothing checks that.
- Measure how many jobs at once are good for a machine: more of them share its CPUs, so each takes longer.
- `max_vms` counts VMs, so with larger VMs more jobs run within the same limit.
- With `wait_for_slot`, jobs wait only until there are enough of them for the VM that would be next.
- A VM keeps the numbers that it was created with. A change counts for new VMs.

Instead of a fixed order, the fleet can take the kind of VM on which a job costs least at the prices of now: [Choosing VMs by their cost](cost.md).

### A new VM for each job

Normally a VM takes one job after the other. With `reuse: false` each job gets a VM that no other job has used, and the VM is deleted after it:

```yaml
profiles:
  fleet-release:
    slots: 1                     # required with it
    reuse: false
    max_retries: 0               # optional: a job that was lost with its VM is not repeated
    job_memory: 12g
    vms:
      - { type: e2-standard-4, zone: europe-west1-b, spot: false }
```

- Every job waits for the start of a VM, about a minute and a half, and pays for it.
- `wait_for_slot` and the soft limit have no effect on such a profile. `max_vms` and the daily limit do.
- It needs no new VM image.

## 7. Workflows

```yaml
jobs:
  test:
    runs-on: fleet    # the name of a profile that the repository has in the configuration
```

With `runs-on: ${{ vars.CI_RUNNER || 'ubuntu-24.04' }}` a variable of the repository switches between the fleet and GitHub's runners.
The controller can also choose for each job, by order and limits: [Sending jobs where there is room](route.md).

## Watching it

A page, metrics and an MCP server show what the fleet does: [Watching a fleet](watching.md). The port of the container is the one in
`status.listen`; publish it only on an internal address, for example with `--publish 127.0.0.1:8080:8080`.

The log has one JSON line for each decision, with its reason. `delete VM` must follow every `create VM`. To be sure, look at the
cloud itself:

```bash
gcloud compute instances list --filter labels.runner-fleet=example
```

To remove a fleet, stop the controller and delete these VMs. Without the controller, a VM that has no job shuts itself down after 30
minutes, but **its disk stays and costs money** until a controller or you delete it.

## What is missing

- A job that is lost with a Spot VM starts again from its beginning, when its workflow run has ended (up to `max_retries` times).
  Jobs that must not be interrupted halfway, for example because they publish something, belong in a profile with `spot: false`.
- Jobs of one VM share its kernel, except with [a new VM for each job](#a-new-vm-for-each-job). Use the fleet only for code that you trust
  ([design, section 7](design.md#7-security)).
