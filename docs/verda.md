# A fleet at Verda

**New.** One short trial at the real Verda worked, with one VM at a time: [what it showed, and what not yet](design.md#6b-verda). Begin with
`max_vms: 1`, and look at Verda's console while the first jobs run.

Verda (formerly DataCrunch) works beside Google and AWS or instead of them. This page is about what is different there; the GitHub App, the
controller and the rest are in [Setting up a fleet](setup.md). In all examples the fleet is called `example`.

## Read this first: Verda ends no VM by itself

Google and AWS delete each VM after its maximum run time, whatever happens to runner-fleet. Verda has nothing like it, and a VM that shuts itself
down still costs money. Its keys cannot be limited either, so none may be on a VM that runs jobs. So **something outside must end the VMs**:

| | Ends VMs |
|---|---|
| The controller | As in every cloud, and every 5 minutes also what is past its end or left over |
| **The guard**, `runner-fleet guard` | The same, without the controller. You run it every 10 minutes somewhere else |
| Your balance | At zero Verda ends everything. This is the last limit |

**What is left:** if the controller *and* the guard are down, the VMs cost money until the prepaid balance is used up. So keep the balance small and
**automatic top-up off**. If the guard is down alone, the controller creates no new VM at Verda after an hour, and uses the other clouds.

## 1. Account

- A project for this alone. The controller deletes only what has the tag of its fleet, but the balance belongs to the whole project.
- Automatic top-up off.
- API credentials (a client id and a secret) in two files. A second pair for the guard, so that each can be replaced alone. They can do
  everything in the project, so they belong only where the controller and the guard are.

## 2. Bucket

The orders and reports of the VMs, the memory of the controller, the sign of the guard and the bundle are in a private bucket. It can be in Verda's own
object storage or at any other that speaks the protocol of S3, has links that are signed beforehand, and shows every change at once. The access key and its secret are two more files. Verda's
keys for this storage reach all buckets of the project.

At Verda the bucket stops working at a balance of zero, but then the VMs have ended too. The clean-up of old objects is done by the controller and
the guard: nothing is kept for longer than 9 days except the bundle.

## 3. Bundle

There is no image to build. A VM starts with Verda's plain Ubuntu 24.04 and installs what it needs from the bucket. Build that bundle on any
amd64 Linux machine with Docker and `zstd`; it creates nothing in any cloud:

```bash
images/vm/bundle.sh /tmp/bundle
aws s3 cp --recursive --endpoint-url https://objects.example.com /tmp/bundle s3://example-fleet-verda/runner-fleet/bundle/
```

It holds the packages of Docker and Sysbox, the agent and the image of the jobs. Build it again now and then, as [the image at
Google](setup.md#2-vm-image); the next VM uses it. Without it no VM is created.

The controller waits up to 10 minutes for the first sign of a VM at Verda, instead of 5. What a VM did while it installed itself is in the bucket, at
`example/mail/<VM>/install.log`, with the time of each step. In the trial a VM was ready about a minute after its order.

## 4. Guard

The same program and the same configuration file as the controller. It looks once and ends, so run it by cron, a timer or anything else **every 10 minutes**, on a
machine that does not fail together with the controller, and never on a VM of the fleet:

```bash
*/10 * * * * docker run --rm --volume /etc/runner-fleet:/etc/runner-fleet:ro ghcr.io/michalwy/runner-fleet:0.0.200 guard -config /etc/runner-fleet/runner-fleet.yaml
```

The image is there for amd64 and arm64, and `0.0.200` stands for the version that you use. The guard needs the four files below `provider.verda`, but not the key of
the GitHub App. It deletes, of this fleet only:

- VMs that are past their end, which is written on each one: `max_age` and 6 hours after its creation. One without a readable end is deleted at that age, with the longest
  `max_age` of all profiles.
- VMs that are off or have failed, when they are older than 15 minutes.
- Disks without a VM, also those in the trash, which cost money too, when they are older than 15 minutes.

It ends with an error if something could not be deleted or the balance is below `min_balance`, so let somebody hear of that. Each time that all is well it leaves a sign in the
bucket. The controller needs it to create VMs.

## 5. Configuration

```yaml
provider:
  verda:
    client_id_file: /run/secrets/verda-client-id
    client_secret_file: /run/secrets/verda-client-secret
    bucket: example-fleet-verda
    bucket_endpoint: https://objects.example.com
    bucket_region: eu-north-3
    access_key_file: /run/secrets/bucket-access-key
    secret_key_file: /run/secrets/bucket-secret-key
    max_vms: 3

profiles:
  fleet:
    slots: 2
    job_memory: 6g
    docker_memory: 4g
    vms:
      - { type: CPU-TURIN.8V.32G, zone: FIN-03, spot: true, slots: 4, job_memory: 7g }
      - { type: n4d-standard-4, zone: europe-west1-b, spot: true }
```

- `zone` is Verda's location, such as `FIN-03` or `us-southwest-1`. This is also how the cloud is known. A type can be in stock in one location and not in another, so
  name several, each as an entry of its own. The guard reads the same file: give it the new version too before you add a location that the old one does not know.
- The bucket can be in any location. Far away from it a VM takes longer to fetch the bundle.
- `docker_memory` is worth it here: the disks are on the network.
- `min_balance` (default 10, in the currency of the account): with less, no new VM. Jobs that run go on.
- `guard_within` (default `1h`): how long ago the guard may have run. `0s` turns the check off; then you alone know whether there is a guard.
- `spot_min_commitment` (default `false`): Verda does not take a Spot VM back in its first 10 minutes, and you pay for these in any case.
- `max_age` is at most `160h` for a profile with VMs at Verda, because the links to the mailbox end after a week.
- With several clouds give each its own `max_vms`, for [the same reasons as at AWS](aws.md#5-configuration). If Verda does not answer, the others go on.
- The files are read each time, so new keys need no restart.
- In the account there will be an SSH key `runner-fleet-` and the name of the fleet, because Verda creates no VM without one. The controller adds it and nobody has its private half.
- [Choosing by cost](cost.md) works without any other permission. Verda has the same price in all locations.
- Only amd64 types.

## Spot VMs

Verda takes a Spot VM back **without a warning**. It is simply gone from the list, exactly like one that somebody has deleted. So the controller writes down
what it deletes itself, and everything else counts as taken back: its jobs are repeated as in the other clouds, up to `max_retries`. That includes a VM that you delete by hand. If the controller did not
run when it happened, a job that failed by itself shortly before may be repeated once too.

## Looking at it

The VMs of the fleet have the tag `runner-fleet` with its name, and `runner-fleet-end` with their end in seconds since 1970. To remove a fleet, stop the controller, and let
the guard run until it says that there is nothing left, or delete the VMs with their disks in Verda's console.
