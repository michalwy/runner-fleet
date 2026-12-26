# Watching a fleet

With this in the configuration, the controller listens on one port:

```yaml
status:
  listen: ":8080"
```

| Path | What |
|---|---|
| `/` | Page for people: what waits and why, the VMs and what runs on them, the jobs that wait, run and have ended, charts of the last 24 hours, the last decisions, warnings and errors. It is new every 10 seconds ([more](#the-page-during-an-update)) |
| `/jobs` | All jobs that wait or run, and those that ended in the last 24 hours |
| `/log` | The last 200 decisions, warnings and errors |
| `/history` | The numbers of the charts as a table |
| `/metrics` | Metrics for Prometheus |
| `/mcp` | MCP server for AI assistants (streamable HTTP) |
| `/healthz` | `200` while the program runs, for whatever starts it again. It says nothing about GitHub or the cloud: the metrics do |

**Everybody who reaches the port may read all of it**, names of repositories and jobs included, and there is no encryption. Keep it
on an internal network, and never open it to the internet. All of it only reads, except the switch between [variants](variants.md)
and the form for [settings](settings.md), if you allow them.

Without `status` nothing listens. The log says the same as the page, one JSON line for each decision.

The small icon at VMs, kinds of VMs and jobs says in which cloud they are. A cloud without an icon shows its name.

A VM that is **deleting** says why and for how long. Its runners are taken away from GitHub first, then the cloud gets the order. The VM
stays on the page and counts for the limits until the cloud does not list it any more, usually within a minute or two.

## Jobs that wait or run

They are at the top of the list of jobs, with the time that they have waited or run so far. When a job ends it moves down to the others.

GitHub's messages do not name every job, so the controller asks for the names: at most every few seconds, and only while something waits or a
name is missing. New jobs can be in the numbers some seconds before they are in the list. The question costs one call for each workflow run that
goes on, and all repositories together take at most 1800 of the 5000 calls that GitHub allows in an hour.

If the fleet is full or at a limit, GitHub keeps the other jobs back and does not count them. The page finds them within a minute and counts them
as waiting.

## Jobs that ended

For the last 24 hours the page shows for each repository how many jobs ended with which result, how many were lost with their VM and
repeated, and how long they waited and ran on average. A chart shows them per hour, and a list links the last ones to their runs at GitHub. The list on the
page ends after 100 jobs, and `/jobs` has all.

This **survives a restart**, without a database and without Prometheus. After its start the controller asks GitHub which jobs of the last 24
hours ran on runners of this fleet. So the jobs that ended while no controller ran are there too.

- It needs no permission that the fleet does not have already. It is one call for each workflow run, at most 300 for each repository, once
  for each start. With more runs the oldest ones are missing.
- It happens in the background and can take some minutes. The page says since when the list is complete, and why not for longer.
- Jobs that ended without ever having a runner are not in it.

## The last 24 hours

The charts show the VMs, the running and waiting jobs, the longest wait for a runner, the VM hours, and the two limits. A point covers
10 minutes and is the highest value in them. The switch above the charts shows the last 6 hours or the last hour instead, with a point for
every 2 minutes or every minute. The choice is in the address (`/?last=1h`), so it stays when the page is new and can be a bookmark. The VM hours
are always the sum of the 24 hours before each point, because that is what the daily limit counts.

The history is in the memory of the controller, so it begins again when that restarts. Only the waits come back from GitHub, for the jobs
that ended in the last 24 hours.

If a Prometheus collects the metrics below, the controller can read the time before its start back from there. It needs no database then:

```yaml
status:
  listen: ":8080"
  prometheus:
    url: http://prometheus:9090
    selector: job="runner-fleet"    # labels of this fleet; needed if Prometheus knows more than one
```

- It also tells how many VMs of each variant there were, so the VM hours of the variants survive a restart. Without it, the hours of VMs that
  were gone before the start are only in the total, and the page says how many these are.
- The controller asks at its start and every 10 minutes, with `GET /api/v1/query_range` only and without a password.
- Nothing waits for Prometheus. While it does not answer, the log says so and the charts show what is in memory.
- It should collect at least once a minute. What it did not collect stays a gap.
- The history is only for the page. No decision depends on it. The limit of VM hours is counted from what the cloud says.
- A [dry run](dry-run.md) does not read it.

## The page during an update

A small script gets the new content every 10 seconds. While the controller does not answer, or a proxy in front of it answers with an error, the
last content stays, with a note of when it is from. The page tries again every 5 seconds and goes on by itself. Without scripts the browser loads the
whole page again, and then a failure ends in its error page.

Times are written as how long ago they were. In the lists of jobs and decisions, those of more than an hour ago are the time itself, with the date
if it was another day. Point at a time to see it to the second. The script keeps them right while the page is open, also without a connection. All
times, those of the charts too, are in UTC.

How to have hardly any gap at all is in [setup](setup.md#update).

## Metrics

| Name | Labels | Meaning |
|---|---|---|
| `runner_fleet_active` | | 1 if this controller has the session with GitHub, knows the VMs and decides. With two clouds one is enough, if the other one has [a limit of its own](aws.md#5-configuration) |
| `runner_fleet_dry_run` | | 1 if the VMs and the runners are only imagined ([dry run](dry-run.md)) |
| `runner_fleet_jobs` | `repository`, `profile`, `state` | Jobs that GitHub has assigned, without those that it keeps back at a limit: `waiting`, `running`, or `missing`, whose runner is gone |
| `runner_fleet_job_wait_seconds` | `repository`, `profile` | Histogram: from the queue at GitHub until a runner had the job. GitHub is asked for it, so it comes some seconds after the start |
| `runner_fleet_job_run_seconds` | `repository`, `profile` | Histogram: from then until the job ended |
| `runner_fleet_job_wait_recent_max_seconds` | | The longest wait of the jobs that got a runner in the last 10 minutes |
| `runner_fleet_jobs_finished_total` | `repository`, `profile`, `result` | Jobs that ended |
| `runner_fleet_jobs_lost_total` | `repository`, `profile` | Jobs that ended because their VM was gone |
| `runner_fleet_jobs_repeated_total` | `repository`, `profile` | Lost jobs that were started again |
| `runner_fleet_jobs_given_up_total` | `repository`, `profile` | Jobs that were lost more often than `max_retries` allows |
| `runner_fleet_paused` | `repository`, `profile` | 1 if nothing starts for a repository because it is public |
| `runner_fleet_vms`, `runner_fleet_vms_limit` | `profile`, `variant`, `state` | VMs: `starting`, `ready`, `broken`, `deleting`. The limit is `max_vms` and has no labels |
| `runner_fleet_vm_hours`, `runner_fleet_vm_hours_limit` | | VM hours of the last 24 hours, and `max_vm_hours_per_day` |
| `runner_fleet_vm_hours_assumed` | | Hours that count for the limit too, for a time before the start of which nothing is known. 0 if the VM hours are complete |
| `runner_fleet_variant_active` | `profile`, `variant` | 1 if new VMs are of this [variant](variants.md) |
| `runner_fleet_variant_vm_hours` | `profile`, `variant` | The part of a variant in the VM hours. VMs that were deleted before the start are in it only if [Prometheus is read](#the-last-24-hours) |
| `runner_fleet_price_usd_per_hour` | `cloud`, `type`, `zone`, `spot` | What a kind of VM costs, with `extra_price`, as far as it is known: [by cost](cost.md) |
| `runner_fleet_slots` | `profile`, `state` | Slots of the VMs that are ready: `busy` or `free` |
| `runner_fleet_github_answered_timestamp_seconds` | `repository`, `profile` | When GitHub last answered. It does so at least every minute |
| `runner_fleet_cloud_answered_timestamp_seconds` | `cloud`, only with two clouds | When the cloud last listed the VMs, 0 if it has not since the start. It is asked every 30 seconds, and every 10 while a VM is being deleted |
| `runner_fleet_errors_total` | `kind` | Errors in the log, by message |

Jobs that wait for a slot because of `wait_for_slot` or `soft_max_vms` are among the waiting ones. The page and `get_fleet` say how many and why, and the log has a line
when it begins.

Counters begin at zero when the controller starts. The VM hours do not: the controller asks the cloud for
the VMs that were there before. If it does not get them, or not for the whole day, the tile with the VM hours says so,
with the reason when you point at it
([why, and what happens then](design.md#vm-hours-after-a-restart)).

Worth an alert:

```yaml
groups:
  - name: runner-fleet
    rules:
      - alert: RunnerFleetNotWorking
        expr: max(runner_fleet_active) == 0 or absent(runner_fleet_active)
        for: 10m
      - alert: RunnerFleetCloudSilent    # with two clouds the other one goes on
        expr: time() - runner_fleet_cloud_answered_timestamp_seconds > 300 and on(instance) runner_fleet_active == 1
        for: 5m
      - alert: RunnerFleetVMHours        # above the limit no new VM is created
        expr: runner_fleet_vm_hours > 0.8 * runner_fleet_vm_hours_limit
      - alert: RunnerFleetVMHoursUnknown # new VMs may have to wait
        expr: runner_fleet_vm_hours_assumed > 0
        for: 30m
      - alert: RunnerFleetJobsWait
        expr: sum(runner_fleet_jobs{state="waiting"}) > 0 and sum(runner_fleet_jobs{state="running"}) == 0
        for: 15m
```

With a second cloud in the configuration, `runner_fleet_cloud_answered_timestamp_seconds` gets the label `cloud` and one series for each. With a single cloud it has
no label. `{cloud=~"|google"}` finds Google in both cases, and `max without(cloud) (...)` says when any cloud last answered.

A controller that is broken cannot report that a VM was left behind. A budget alert of the cloud can.

## An AI assistant

The MCP server has two tools, and neither changes anything: `get_fleet` returns what the page shows, with a list of what keeps jobs
waiting, and `list_decisions` returns the last lines of the log. For Claude Code:

```bash
claude mcp add --transport http runner-fleet http://runner-fleet.internal:8080/mcp
```
