# Watching a fleet

With this in the configuration, the controller listens on one port:

```yaml
status:
  listen: ":8080"
```

| Path | What |
|---|---|
| `/` | Page for people: what waits and why, the VMs and what runs on them, the last decisions. It loads itself again every 10 seconds |
| `/metrics` | Metrics for Prometheus |
| `/mcp` | MCP server for AI assistants (streamable HTTP) |
| `/healthz` | `200` while the program runs, for whatever starts it again. It says nothing about GitHub or the cloud: the metrics do |

**Everybody who reaches the port may read all of it**, names of repositories and jobs included, and there is no encryption. Keep it
on an internal network, and never open it to the internet. All of it only reads, except the switch between [variants](variants.md), if
you allow it.

Without `status` nothing listens. The log says the same as the page, one JSON line for each decision.

## Metrics

| Name | Labels | Meaning |
|---|---|---|
| `runner_fleet_active` | | 1 if this controller has the session with GitHub, knows the VMs and decides |
| `runner_fleet_dry_run` | | 1 if the VMs and the runners are only imagined ([dry run](dry-run.md)) |
| `runner_fleet_jobs` | `repository`, `profile`, `state` | Jobs that GitHub has assigned: `waiting`, `running`, or `missing`, whose runner is gone |
| `runner_fleet_job_wait_seconds` | `repository`, `profile` | Histogram: from the queue at GitHub until a runner had the job |
| `runner_fleet_jobs_finished_total` | `repository`, `profile`, `result` | Jobs that ended |
| `runner_fleet_jobs_lost_total` | `repository`, `profile` | Jobs that ended because their VM was gone |
| `runner_fleet_jobs_repeated_total` | `repository`, `profile` | Lost jobs that were started again |
| `runner_fleet_jobs_given_up_total` | `repository`, `profile` | Jobs that were lost more often than `max_retries` allows |
| `runner_fleet_paused` | `repository`, `profile` | 1 if nothing starts for a repository because it is public |
| `runner_fleet_vms`, `runner_fleet_vms_limit` | `profile`, `variant`, `state` | VMs: `starting`, `ready`, `broken`, `deleting`. The limit is `max_vms` and has no labels |
| `runner_fleet_vm_hours`, `runner_fleet_vm_hours_limit` | | VM hours of the last 24 hours, and `max_vm_hours_per_day` |
| `runner_fleet_variant_active` | `profile`, `variant` | 1 if new VMs are of this [variant](variants.md) |
| `runner_fleet_variant_vm_hours` | `profile`, `variant` | The part of a variant in the VM hours |
| `runner_fleet_slots` | `profile`, `state` | Slots of the VMs that are ready: `busy` or `free` |
| `runner_fleet_github_answered_timestamp_seconds` | `repository`, `profile` | When GitHub last answered. It does so at least every minute |
| `runner_fleet_cloud_answered_timestamp_seconds` | | When the cloud last listed the VMs. It is asked every 30 seconds |
| `runner_fleet_errors_total` | `kind` | Errors in the log, by message |

Counters begin at zero when the controller starts. After a restart the VM hours lack the VMs that were deleted before.

Worth an alert:

```yaml
groups:
  - name: runner-fleet
    rules:
      - alert: RunnerFleetNotWorking
        expr: max(runner_fleet_active) == 0 or absent(runner_fleet_active)
        for: 10m
      - alert: RunnerFleetVMHours        # above the limit no new VM is created
        expr: runner_fleet_vm_hours > 0.8 * runner_fleet_vm_hours_limit
      - alert: RunnerFleetJobsWait
        expr: sum(runner_fleet_jobs{state="waiting"}) > 0 and sum(runner_fleet_jobs{state="running"}) == 0
        for: 15m
```

A controller that is broken cannot report that a VM was left behind. A budget alert of the cloud can.

## An AI assistant

The MCP server has two tools, and neither changes anything: `get_fleet` returns what the page shows, with a list of what keeps jobs
waiting, and `list_decisions` returns the last lines of the log. For Claude Code:

```bash
claude mcp add --transport http runner-fleet http://runner-fleet.internal:8080/mcp
```
