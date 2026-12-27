# Choosing VMs by their cost

Without this, a fleet tries the entries of `vms` in the order that you wrote. With `choose_by` it takes for each new VM the kind with the lowest cost of
a job, or the fastest one, at the prices of now. It is a setting of a [variant](variants.md), or of a profile without variants.

**New.** Reading the prices works with the real Google Cloud. AWS and Verda have only been tested as pretended clouds.

```yaml
provider:
  google:
    # ...
    extra_price: 0.01            # USD for each hour: what a VM costs besides its machine, such as the address and the disk; default 0
profiles:
  fleet:
    default_variant: cheap
    variants:
      cheap:
        choose_by: cost
        slots: 2
        job_memory: 6g
        vms: &kinds
          - { type: n4d-standard-4, zone: europe-west1-b, spot: true, disk_type: hyperdisk-balanced, job_time: 0.75 }
          - { type: e2-standard-4, zone: europe-west1-c, spot: true, job_time: 1 }
          - { type: n4d-standard-8, zone: europe-west1-b, spot: true, disk_type: hyperdisk-balanced, slots: 5, job_time: 0.9 }
          - { type: e2-standard-4, zone: europe-west1-b, job_time: 1, price: 0.15 }    # an invented price
      fast:
        choose_by: time
        max_price: 0.25
        slots: 2
        job_memory: 6g
        vms: *kinds
```

(All numbers are invented.)

## What is compared

**Cost of a job = price of the VM for an hour x `job_time` / `slots`.**

- **`job_time`** is how long your jobs take on this machine, compared with the others. Measure it with all slots in use, because jobs side by side are slower. Only the
  proportions matter: 0.75 and 1 mean the same as 1.5 and 2. Every kind of VM needs it.
- **`slots`** is the number of jobs at once, of this kind or of the variant. The comparison assumes that the VM is full. A large VM with one job costs more than it says, so
  use it together with `wait_for_slot` or a soft limit.
- **`price`** is the price of the machine in USD for an hour. The clouds tell those of Spot VMs, and then it only counts until they have answered. For on-demand VMs you have to
  write it; without it they come last.
- **`extra_price`** below each cloud of `provider` is added to every price of that cloud, also to `price`.

| Setting | Meaning |
|---|---|
| `choose_by: cost` | The lowest cost of a job |
| `choose_by: time` | The shortest `job_time`; of those that are about as fast, the lowest cost |
| `similar` | Those that are worse than the best one by this part count as equal, and one of them is drawn for each VM, so that the cloud rarely takes all back at once. Default `0.1`, which is 10 % |
| `max_price` | A kind of VM that costs more than this in USD for an hour, `extra_price` included, is not used, even if jobs wait. On-demand VMs need a `price` then |

**The same machine in several zones** is worth it above all at AWS, where each zone has its own price. YAML can copy an entry, so that you write only what differs:

```yaml
vms:
  - &large { type: m7i.2xlarge, zone: us-east-1a, spot: true, slots: 4, job_time: 1.5 }
  - { <<: *large, zone: us-east-1b }
  - { <<: *large, zone: us-east-1c }
```

A different number of `slots` needs its own `job_time`, because more jobs side by side take longer.

If a cloud has no room for the best one, it is left alone for some minutes, and the best of the others is next. After a job was lost twice, the next VM is an on-demand one, chosen in
the same way, if there is one below `max_price`.

## Where the prices come from

The controller asks at the start and then every hour. If that fails, it asks again after 10 seconds, then less and less often, and at once when the cloud answers again. The page
says it only after 3 minutes, or if a permission is missing, and the log has the whole error. This needs one more permission in each cloud. **Without it everything goes on**, only in the order of the configuration.

| Cloud | Source | Permission of the controller |
|---|---|---|
| Google | [Price history](https://docs.cloud.google.com/compute/docs/instances/view-spot-preemption-price), one price for a region. A preview of Google | `compute.advice.capacityHistory` on the project; a custom role can have it |
| AWS | [Spot price history](https://docs.aws.amazon.com/AWSEC2/latest/APIReference/API_DescribeSpotPriceHistory.html), one price for a zone | `ec2:DescribeSpotPriceHistory` on `*` |
| Verda | The list of instance types, one price for all locations | None besides its key |

**If a price cannot be read,** the last known one counts, then `price` from the configuration. A kind of VM without any price comes after all others, in the order
of `vms`. If no price is known at all, that is simply the order of `vms`, with its groups. So keep that order sensible. A new controller does not know the last prices of the
one before it.

### Earlier prices

The page shows the prices of the last 30 days, for people only: no choice depends on them.

| Cloud | How far back |
|---|---|
| Google | All 30 days, from the start on |
| AWS | All 30 days, from the start on |
| Verda | It does not tell what a Spot VM cost before. So the controller remembers the prices that it has read, and with a [database](statistics.md) also the controllers after it |

No other permission is needed than for the prices of now. A controller asks for them once after its start, and adds what it reads every hour.

## Seeing it

The [status page](watching.md) shows for each kind of VM its price, [how old that is](watching.md#what-the-machines-of-a-profile-did), its cost and its place now. Point at the
machine of a VM to see why it was chosen, with the estimated cost of a job then. The log line `create VM` has the same in `choice`. The log and the page say
why prices cannot be read. `runner_fleet_price_usd_per_hour` has the prices as a metric.

What the VMs and the jobs cost in the last 24 hours is on the page too: [what it costs](watching.md#what-it-costs).

[`simulate`](simulate.md) uses `job_time`, and `price` instead of the prices of now. The [dry run](dry-run.md) asks no cloud, so it knows only `price`.
