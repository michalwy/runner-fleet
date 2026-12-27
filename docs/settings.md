# Changing settings while the fleet runs

Some settings decide how much a fleet costs and how long jobs wait. You can change them on the [status page](watching.md), without a new
configuration and without a restart:

| Setting | What it does |
|---|---|
| `limits.soft_max_vms` | With this many VMs of a [variant](variants.md) or more, its jobs wait for a slot. `0` is no soft limit. It counts for each variant by itself and cannot be more than `max_vms` |
| `limits.soft_max_wait` | After this time, such as `15m`, a job may get a VM above the soft limit, up to `max_vms` |
| `profiles.<name>.variants.<variant>.soft_max_vms`, `.soft_max_wait` | The same for one variant. `default`: as the one below `limits` |
| `profiles.<name>.soft_max_vms`, `.soft_max_wait` | The same for a profile without variants |
| `profiles.<name>.idle_timeout` | How long a VM stays without a job, such as `90s` or `5m` |
| `profiles.<name>.wait_for_slot` | How long jobs that would not fill a new VM wait for a slot of the others: `10m`, `0s` for not at all, or `forever` |

It needs the same as the switch between [variants](variants.md), but no variants: a place for what you chose, and a password to sign in with.

```yaml
choices:
  kubernetes: { config_map: runner-fleet-choices }    # or file: { path: ... }
status:
  listen: ":8080"
  password_file: /run/secrets/switch-password
```

What the place and the password need, permissions in Kubernetes included, is in [variants](variants.md#the-password).

- **The configuration has the defaults.** The page shows which settings differ from it, and one button goes back to it. A setting that you
  did not change follows the configuration when that changes.
- **A change counts at once**, also for the VMs that exist. It stays until somebody changes it again, also after a restart.
- **The hard limits, `max_vms` and `max_vm_hours_per_day`, are only in the configuration.** They bound the cost, so the page shows them and
  cannot raise them.
- Each change is a line in the log, with the old and the new value.
- A value that is wrong, or a setting of a profile that the configuration does not have any more, does not count, and the page says so.
- While the place does not answer, the last known values count; right after a start those of the configuration.

The controller reads the place every minute, so a person or a program can write there too. The key is `setting.` and the name:

```bash
kubectl patch configmap runner-fleet-choices --patch '{"data": {"setting.profiles.fleet.idle_timeout": "2m"}}'
```

What other values would have cost with your own jobs says the [simulator](simulate.md).
