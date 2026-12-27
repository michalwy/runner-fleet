# Dry run: what the fleet would do with your jobs

```bash
runner-fleet run -config runner-fleet.yaml -dry-run -label fleet=ubuntu-24.04
```

The controller works as always, with the same policy, limits and log, but **only the jobs are real**. The VMs and the runners exist only
in its memory. It creates nothing, changes nothing at GitHub, does not talk to the cloud, and needs no key for it. So nothing costs
money, and your workflows go on where they run now.

- **`-label profile=label`** says which jobs count for a profile: those that have this label in `runs-on` today. Repeat it for
  more profiles. Without it, the jobs with the name of the profile count, for example those of a fleet that already works.
- With `status.listen` in the configuration, the [status page](watching.md) shows the imagined fleet and says that it is one. Leave it
  running for some days, and `runner_fleet_vm_hours` tells what such a fleet would use.
- [Variants](variants.md) and changed [settings](settings.md) can be read, but the page does not change them. `login_to_read` counts here too.

To compare many settings with jobs of the past, use [the simulator](simulate.md).

## What it needs

The configuration, a GitHub App that is installed for the repositories, and its key. For a dry run, *Actions: read* and *Metadata:
read* are enough. The project, subnet and image in the configuration need not exist yet.

It asks GitHub every 30 seconds for the runs that go on, and for the jobs of each. With 5 runs at once these are about 850 requests in an
hour for one repository, of the 5,000 that an App has for all repositories of an owner.

## What it leaves out

- An imagined runner takes a job as soon as it could, 1 to 2 minutes after the job was queued if a VM must start, and keeps it until the
  real job ends. So a job seems shorter than it would be on the fleet, by the time that it waits. With more slots than now, real jobs
  get slower.
- A job that ends before an imagined runner could have it does not count.
- Every VM can be created, and none is taken back.
