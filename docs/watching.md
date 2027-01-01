# Watching a fleet

With this in the configuration, the controller listens on one port:

```yaml
status:
  listen: ":8080"
```

| Path | What |
|---|---|
| `/` | Page for people: what waits and why, the VMs and what runs on them, the jobs that wait, run and have ended, charts of the last 24 hours, the last decisions, warnings and errors. It is new every 5 seconds, or as often as you choose ([more](#the-page-during-an-update)) |
| `/jobs` | All jobs that wait or run, and those that ended in the last 24 hours, with filters |
| `/log` | The last 200 decisions, warnings and errors |
| `/statistics` | Statistics of up to a year, only with a database: [manual](statistics.md) |
| `/history` | The numbers of the charts as a table |
| `/metrics` | Metrics for Prometheus |
| `/mcp` | MCP server for AI assistants (streamable HTTP) |
| `/healthz` | `200` while the program runs, for whatever starts it again. It says nothing about GitHub or the cloud: the metrics do |

**Everybody who reaches the port may read all of it**, names of repositories and jobs included, unless the pages need [a login](#the-login), and there is no encryption. Keep it
on an internal network, and never open it to the internet. All of it only reads, except the switch between [variants](variants.md)
and the form for [settings](settings.md), if you allow them.

### The login

```yaml
status:
  listen: ":8080"
  password_file: /run/secrets/switch-password    # 12 characters or more
  login_to_read: true
```

With `login_to_read` all pages for people need a login with [the password](variants.md#the-password), which a browser remembers for 7 days. Without it only switching and changing settings do.

**Programs do not sign in, so `/metrics`, `/mcp` and `/healthz` stay open** for everybody who reaches the port. The MCP server tells the same as the page, names of repositories and jobs and
the log included, and the metrics have names of repositories, costs and, with a database, names of jobs. If that is too much, let only Prometheus and your assistant reach these paths, for example with a proxy in front.

### What the page shows

Without `status` nothing listens. The log says the same as the page, one JSON line for each decision.

The small icon at VMs, kinds of VMs and jobs says in which cloud they are. A cloud without an icon shows its name.

With several profiles, the VMs are listed for each of them, in the order of the configuration, with the number of VMs, jobs and free slots. A slot is free if it can take a job now, so those of VMs that
start, finish or are broken do not count.

The top right of each VM says with an icon and a word what it does, with a square for each slot, which is full while a job is in it:

| | |
|---|---|
| **starting** | It was ordered and has not said yet that it is ready |
| **working** | It has at least one job |
| **idle** | It is ready and has no job |
| **finishing** | It gets no new job, for example because another variant is active, and goes after its last one |
| **deleting** | See below |
| **broken** | Something is wrong with it, or the cloud takes it back. It gets no new job |

A VM that is **deleting** says why and for how long. Its runners are taken away from GitHub first, then the cloud gets the order. The VM
stays on the page and counts for the limits until the cloud does not list it any more, usually within a minute or two.

The page is new every 5 seconds, and **nothing on it moves when something comes or goes** on a wide screen: every block is always there. What keeps jobs waiting is
one short line in the block of the jobs, with the most important reason for each profile. A click opens the whole list, which stays open. What is serious is in the first line of the page: the controller decides nothing or waits for GitHub to take over, a cloud
does not answer, or the VM hours are used up.

**The title of the page says it in short**, so a look at the tab of the browser is enough: `►7 ○3` are 7 jobs that run and 3 that wait in the fleet, `idle` is neither. `▲` before it means that something serious is in the first
line of the page, and `▲ No connection` that the numbers are old. The list of all jobs and the statistics have it too. A browser slows down a tab that nobody sees, so there it can be a minute old.

When the numbers at the top are out of sight, **a thin bar with the most important ones stays at the top of the window**: the queue with the time that the oldest job waits, the jobs that run, the VMs and the VM hours
with their limits, and the cost. It lies over the page and moves nothing. The sign before the name is red as soon as something serious is in the first line of the page, and on a wide screen the bar says what. Each number
leads to its block, and the name to the top. The choice of how often the page is new moves into the bar too. A narrow screen has only some of them.

## Jobs that wait or run

The jobs and the VMs come first on the page, right below the numbers, so both are in sight without scrolling. Only with [`route`](route.md#what-it-does) there is a block between them: where new jobs go now, which places get none, and why, and how many of the free minutes are left.
The button at the corner of the jobs shows **the state, the numbers, the jobs and the VMs as large as the window**, above the page: the same blocks, which stay new, with most of the room for the jobs. It is the view for a screen
that somebody looks at all day. The button there, `Esc` or a click beside it goes back. In a window below 1,400 pixels the VMs and the numbers are below the jobs.

Jobs that wait or run are at the top of their list, with the time that they have waited or run so far. When a job ends it moves down to the others. In every list of jobs **the line has a light colour for the state**: blue if the job
runs, which slowly gets stronger and weaker, amber if it waits, red if it failed, and grey text if it was cancelled. One that succeeded has none, because most do, and so the others stand out.

GitHub's messages do not name every job, so the controller asks for the names: at most every few seconds, and only while something waits or a
name is missing. A job is never in the list twice: if a runner has one and GitHub has not said which, the job that has waited longest is shown as "starting" until
the name comes, usually after a few seconds. At first GitHub says only how many jobs wait, so a new one can be in the list as "name follows" for some seconds. It counts from the moment when the controller heard of it. A VM may start already, because for that the number is enough. The question costs one call for each workflow run that
goes on, and all repositories together take at most 1800 of the 5000 calls that GitHub allows in an hour.

Now and then GitHub takes minutes to make the jobs of a workflow run, and until then no runner can take one. With [`elsewhere`](elsewhere.md) such **a run without jobs** is at the top of the list after 2 to 3 minutes,
as "no jobs yet" with the name of its workflow, a link and the time that it waits. The fleet cannot help there. It is not a job, so it is in no number. Among those of the fleet are all of its repositories,
because nobody can say yet where the jobs will run. A run that waits for another one because of `concurrency`, or for a permission, is not meant.

If the fleet is full or at a limit, GitHub keeps the other jobs back and does not count them. The page finds them within a minute and counts them
as waiting.

## Jobs that ended

For the last 24 hours the page shows for each repository how many jobs ended with which result, how many were lost with their VM and
repeated, and how long they waited and ran on average. A chart shows them per hour, and a list has the last ones. The list on the
page ends after 100 jobs, and `/jobs` has all.

With a [database](statistics.md) **the name of a job leads to its page in the statistics**, with its numbers, how it does on each kind of machine and its last runs. The small icon before the name leads to this run at GitHub,
in a new tab. It is the same in all lists and at the VMs. Without a database there is no such page, so the name itself leads to GitHub. In the first seconds of a job GitHub may not have said yet which workflow it belongs to, and
then its name leads nowhere.

The column "For" says **what a job runs for**: the branch or tag of a push such as `main`, a pull request with a link to it, `schedule`, or `manual` if somebody started it by hand. Point at it to
see the branch too. GitHub tells the number of a pull request only as long as it is open. The controller remembers it, and with a [database](statistics.md) the next one knows it too. Otherwise the list
says only `PR`, with a link that searches for it by its branch.

The name of a job begins with its repository.

The column "Flow" is there only with [`route`](route.md#the-flow-of-a-job). It says which way of "Where new jobs go" a job took.

The column "Profile" says which profile a job belongs to, with the icon of the cloud where it runs or ran. A job outside the fleet has no profile, so the name of its place stands there.

### What a job used

The list of jobs on "Now", `/jobs` and the lists in the [statistics](statistics.md) have two more columns as soon as it is known of one job. Point at a number to see the rest. A list beside
another block leaves them out in a window from 1,100 to 1,600 pixels, and the one on "Now" also from 1,900 to 2,100.

| | Meaning |
|---|---|
| CPUs | How many processors the job kept busy on average: its processor time divided by its run time. The hint has the processor time, and for how long something in the job waited for a processor |
| Memory | The most that the job needed at one moment, and that the kernel could not have taken back: its processes and the files in memory, such as [Docker's data](setup.md) there and `/dev/shm`. The hint has both, each at its highest, so together they can be more |
| With copies of files on the disk | The most that the kernel counted for the job. It keeps files from the disk in memory as long as there is room, so this grows to the limit of a job without a need for it |
| Written to the disk | What reached the disk of the VM. How much was there at once is not measured: that would mean to go through all files of the job again and again |

- **It needs a VM image, or [at Verda](verda.md) a bundle, that was built on 28 December 2026 or later**, because the agent on the VM measures it. It is not known of jobs on older VMs, and then there is a dash and no zero. No setting and no permission is needed.
- The agent reads the kernel's counters of the job's container every 2 seconds. Memory that was used for a shorter time can be missing. The job does not notice it, and goes on if it fails.
- Everything in the container counts: the containers that the job starts, its Docker, and the start of the runner, which takes some seconds of processor time.
- It is not known of a job whose VM was lost. If the agent was started again in the middle of a job, the highest memory of it is not known either.
- It is for people only. No decision depends on it.

The page `/jobs` has **filters** for the state, for where a job runs or ran (a cloud, or a place [outside the fleet](elsewhere.md)), for what it runs, for the repository, for the profile if there are several, and for a part of the job's name, in capital letters or not.
A job has to fit all of them, and the page says how many do. They are in the address (`/jobs?state=failed&name=test`), so a link keeps them. The page is new every 30 seconds, or as often as you choose.

With [`elsewhere`](elsewhere.md) the list of jobs on "Now" and the page `/jobs` have **two choices above them**, which count together: "All" or "Fleet", and "All repos", "Private" or "Public". The second one is `repos=private` or `repos=public` in the address.
GitHub says with the workflow runs whether a repository is public. Shortly after a start this may not be known of all of them: their jobs are then only in "All repos", and below the list is how many these are. The rest of "Now" does not change with these choices.

The table of repositories begins with the one that cost most in the fleet, or without prices in the order of the configuration. A click on the title of a column sorts by it, a second one turns
the order round. The choice is in the address (`/?sort=failed`), so it stays when the page is new and can be a bookmark.

This **survives a restart**, without a database and without Prometheus. After its start the controller asks GitHub which jobs of the last 24
hours ran on runners of this fleet. So the jobs that ended while no controller ran are there too. With a [database](statistics.md) they are there at once, and GitHub only adds
those that the database lacks.

- It needs no permission that the fleet does not have already. It is one call for each workflow run, at most 300 for each repository, once
  for each start. With more runs the oldest ones are missing.
- It happens in the background, with 8 calls at a time, and takes from seconds to a few minutes. Meanwhile the list says that more jobs are being loaded. The page says since when the list is complete, and why not for longer.
- Jobs that ended without ever having a runner are not in it.

## The last 24 hours

The charts show the queue depth, the longest wait for a runner, the jobs that run, the VMs, the VM hours, and the two limits. The **queue depth** is how many jobs of the fleet wait for a runner, those
that GitHub keeps back included and those [outside the fleet](elsewhere.md) not. At the top of the page it is there too, with the time that the oldest one waits already. A point covers
10 minutes and is the highest value in them. The switch above the charts shows the last 6 hours or the last hour instead, with a point for
every 2 minutes or every minute. The choice is in the address (`/?last=1h`), so it stays when the page is new and can be a bookmark. The VM hours
are always the sum of the 24 hours before each point, because that is what the daily limit counts.

**Point at a chart** to read its numbers at that time beside the pointer. They stay there and stay new while the page renews itself. On a phone or tablet, tap it. The [statistics](statistics.md) do the same,
also for the small lines in their table. In a browser without scripts they come after a moment, as the browser's own hint.

The history is in the memory of the controller, so it begins again when that restarts. Only the waits come back from GitHub, for the jobs
that ended in the last 24 hours. The time before the start can come from two places, and both together are fine too.

**With a [database](statistics.md)** the controller works it out from the jobs and VMs in there, right after its start and without a setting: the charts, the VM hours of the variants, and
the prices of VMs that are gone. A running or waiting job is only in it after it has ended, and the last seconds before the start can be missing.

**With a Prometheus** it works without a database. If one collects the metrics below, the controller can read the time before its start back from there:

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
- It also tells what the VMs before the start cost for an hour, for [the costs](#what-it-costs).
- The history is only for the page. No decision depends on it. The limit of VM hours is counted from what the cloud says.
- A [dry run](dry-run.md) does not read it.

## What the machines of a profile did

Each profile has one table: a line for each kind of machine, with its settings on the left, and what became of its VMs in the last 24 hours on the right. The bold line of a variant is
the sum. The numbers come from the [database](statistics.md), so without one there are only the settings.

| Column | What it says |
|---|---|
| Order | Which kind is taken for the next VM, as things are now. Those in grey at the end are not used now: see below |
| Price, 30 days | What the VM costs for an hour, with `extra_price`, and a line of the last 30 days: the price at the end of each day in UTC, and today the one now. Point at the line for the numbers. The percentage compares now with the first day of the line. In a window below 1700 px the line is below the price, without the percentage. Each line has a scale of its own. Only Spot VMs whose price is from the cloud have one: [how far back](cost.md#earlier-prices) |
| Price age | How long ago the price was read from the cloud, usually less than an hour. Point at it to see when that was, and since when the cloud has had this price (Verda does not say it). `▲`: it could not be read for longer than 90 minutes. "config": the price is from the configuration |
| Created | VMs that the cloud began to create |
| Taken away | VMs that the cloud took back, with a job or without |
| No capacity | How often a VM was wanted, but the cloud had none or a quota was used up. The next kind was tried then |
| VM time | Hours in which these VMs were there |
| Jobs | Jobs that ended on them |
| Cost, per job | Of the VMs, estimated, and divided by the jobs. So the unused part is in it |
| Unused | The part of the cost for empty slots, and for the time before, between and after jobs |

**In grey, at the end of a variant,** are the kinds that are not used for new VMs now. The numbers of the others leave them out, so the first line is where the next VM comes from.

| Instead of the order | Why |
|---|---|
| `❚❚` and a time | On hold for so much longer, because a VM of this kind failed, for example without capacity: one minute at first, then longer, 15 minutes at most. Point at it to see the reason. A new controller tries all again |
| at limit | Its cloud has as many VMs as its `max_vms` allows. Only if no other kind can be used, one of its VMs makes room |
| no answer | Its cloud has not answered since the start |
| too dear | Its price is above `max_price` |

A grey line without any order is a machine that is not in the configuration any more. The numbers are at most a minute old. If the database does not answer, the last ones stay, and the
line below the tables says from when they are. For any other time see the table "VMs of the profiles" in the [statistics](statistics.md).

## What it costs

If the price of any VM, or of one that the configuration allows, is known ([how](cost.md#where-the-prices-come-from)), the page shows what the VMs of the last 24 hours cost: in total and for each cloud, for each
repository, for each job, and as a chart. Without prices nothing about costs is there. **It is an estimate and not the bill:** the time from the creation of a VM until it is gone,
at its last known price, with `extra_price`. Traffic, storage, snapshots, taxes and discounts are not in it. No decision and no limit depends on it.

| Name | What |
|---|---|
| Cost of a job | The price of its VM / slots x the time that the job ran. So it does not depend on whether the other slots were in use |
| Cost of a repository | The sum of its jobs, those that run now included |
| Empty slots | The other slots of a VM while it had a job at least |
| Idle VMs | A whole VM while it started, waited for a job or was deleted |
| Unused | Empty slots and VMs without a job, as a part of the cost. `wait_for_slot`, a soft limit, `idle_timeout` and the number of slots change it |

**Cost this month**, at the top, needs a [database](statistics.md). It is what the VMs of the fleet cost since the month began in UTC, the unused part included: the sum of the table "VMs of the profiles" for
"This month" in the statistics. "Cost" at the top there is less, because it is only the part for jobs, or more, because it has jobs outside the fleet too. If the first VM in the database is from this month, the
page says since when. The number is at most a minute old. While the database does not answer, the last one stays with a sign.

**The forecasts** below the two costs are for the end of today and of this month, in UTC. "Today" is the calendar day, unlike the 24 hours above it. Each is what was spent so far, and for each hour that is
left what such an hour usually cost in the last 28 days: the same hour of the day, working days and weekends apart. With less than a week of history it does not tell them apart and is called rough, with less than
a day it takes the average of all hours, and with less than 12 hours there is none. The forecasts are for the VMs of the fleet only, and no decision depends on them.

The card of a VM shows at the bottom what it has cost since it was created, and after its first job the unused part. Point at the machine to see [why this kind was chosen](cost.md#seeing-it). After a
restart the unused part is missing until GitHub has said which jobs ended before.

- **What is not known is named.** VMs without a known price are not in the cost, and the page says how many VM hours that are. Jobs that GitHub has not told yet make the
  unused part too large, and the page says so too.
- **After a restart** the clouds say when there were VMs, and GitHub which jobs ran on them. Only the prices of VMs that are gone have to come from
  the [database or Prometheus](#the-last-24-hours). Without them their hours are among those of unknown price for a day.
- **[Jobs outside the fleet](elsewhere.md)** have lines of their own in the table of the costs, one for each place, if one of them has a price: what their minutes cost by the configured list price, without
  discounts. The page says how many jobs have no price. Jobs on [free minutes](elsewhere.md#free-minutes) are called free if the configuration says how many of these there are: they are in no cost, and beside it is what they saved. "Fleet" is the sum of the clouds, and "All" that of everything. All other costs on this page, the figure at the top
  and the chart too, are those of the fleet only.
- **The table begins with what cost most.** A click on the title of a column sorts by it, as in the table of repositories (`/?costs=hours`, and `costs_dir=up` for the smallest first). The clouds
  are sorted apart from the places outside the fleet, so "Fleet" stays the sum of the lines above it.
- Prices are only read for profiles with `choose_by`. For others, `price` of each entry of `vms` counts.

For longer times use the counters in Prometheus. This is the cost of the last 30 days, and the unused part of it:

```promql
sum(increase(runner_fleet_cost_usd_total[30d]))
1 - sum(increase(runner_fleet_jobs_cost_usd_total[30d])) / sum(increase(runner_fleet_cost_usd_total[30d]))
```

The counters lack the time in which no controller ran.

## The page during an update

A small script gets the new content every 5 seconds. The list at the top right changes that to 10 seconds, 30 seconds, a minute or never, and the button beside it loads the
page at once. The browser remembers the choice, for this page and for the [statistics](statistics.md) apart. With "Off" the page says in red how old it is, and its times still
count on. A load only reads what the controller has in memory: it asks neither GitHub nor a cloud nor Prometheus, so it costs no calls. While the controller does not answer, or a proxy in front of it answers with an error, the
last content stays, with a note of when it is from. The page tries again every 5 seconds and goes on by itself. A new controller needs up to a minute until it has the
sessions with GitHub and knows the VMs. For so long, at most 2 minutes, an open page keeps what it shows too and says that a new controller takes over. If the new version has another look, the
page then loads itself once as a whole. Without scripts the browser loads the
whole page again every 10 seconds, and then a failure ends in its error page.

Times are written as how long ago they were. In the lists of jobs and decisions, those of more than an hour ago are the time itself, with the date
if it was another day. Point at a time to see it to the second. The script counts them on each second, by the clock of the controller and also without
a connection: so does the time that a job waits or runs, until it ends. Costs and all other numbers are new with the page. All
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
| `runner_fleet_variant_vm_hours` | `profile`, `variant` | The part of a variant in the VM hours. VMs that were deleted before the start are in it only with [a database or Prometheus](#the-last-24-hours) |
| `runner_fleet_price_usd_per_hour` | `cloud`, `type`, `zone`, `spot` | What a kind of VM costs, with `extra_price`, as far as it is known: [by cost](cost.md) |
| `runner_fleet_vm_price_usd_per_hour` | `vm`, `cloud`, `slots` | What a VM that exists costs now, if that is known. The series ends with the VM |
| `runner_fleet_cost_usd_total` | `cloud` | [Estimated cost](#what-it-costs) of the VMs, in USD |
| `runner_fleet_jobs_cost_usd_total` | `repository`, `profile` | The part of it for slots with a job |
| `runner_fleet_vm_hours_unpriced` | | VM hours of the last 24 hours whose price is not known, so they are not in the cost |
| `runner_fleet_slots` | `profile`, `state` | Slots of the VMs that are ready: `busy` or `free` |
| `runner_fleet_github_answered_timestamp_seconds` | `repository`, `profile` | When GitHub last answered. It does so at least every minute |
| `runner_fleet_cloud_answered_timestamp_seconds` | `cloud`, only with two clouds | When the cloud last listed the VMs, 0 if it has not since the start. It is asked every 30 seconds, and every 10 while a VM is being deleted |
| `runner_fleet_errors_total` | `kind` | Errors in the log, by message |
| `runner_fleet_elsewhere_calls_total` | `repository`, `answer` | Only with [`elsewhere`](elsewhere.md#how-many-calls-it-takes): calls to GitHub about the jobs outside the fleet. The answer has `changed`, or is the `same` as before |
| `runner_fleet_github_calls_left` | `repository` | Only with `elsewhere`: how many calls GitHub still allowed in this hour at the last of them. The fleet's own calls are in it too. Repositories with the same installation of the GitHub App share the number, so do not add them up. Missing if it is not known |
| `runner_fleet_github_fleet_calls_left` | `owner` | Only with `elsewhere`: the same for the App of the fleet, by owner of its repositories, asked once a minute. GitHub does not count that question. With an [App of its own](elsewhere.md#other-repositories) for looking, the metric above is about that one. Missing if it is not known |

With a [database](statistics.md) there are some more, about the last 28 days. The controller calculates them every hour, so nobody who reads the metrics waits for the database.

| Metric | Labels | Meaning |
|---|---|---|
| `runner_fleet_recent_job_run_seconds` | `repository`, `workflow`, `job`, `cloud`, `type` | The middle run time of a job on a kind of machine. Only runs that succeeded count, and the parts of a matrix are one job. Only jobs with 10 runs or more there, and at most the 200 with most runs |
| `runner_fleet_recent_job_runs` | the same | How many runs that rests on |
| `runner_fleet_recent_job_cpu_seconds` | `repository`, `workflow`, `job`, `quantile` | [What a job used](#what-a-job-used): its processor time. `quantile` is `0.5` for the middle value and `0.95` for what one of twenty runs exceeds. Only runs that succeeded and of which it is known count, on all machines together. Only jobs with 10 such runs or more, and at most the 200 with most runs. The same holds for the next four |
| `runner_fleet_recent_job_cpu_wait_seconds` | the same | For how long something in the job waited for a processor |
| `runner_fleet_recent_job_memory_bytes` | the same and `kind` | The highest use of memory. `kind` is `needed` (processes and files in memory together), `processes`, `files`, or `with_cache` (also with copies of files on the disk) |
| `runner_fleet_recent_job_disk_written_bytes` | the same as the first | What it wrote to the disk of the VM |
| `runner_fleet_recent_job_usage_runs` | `repository`, `workflow`, `job` | How many runs these numbers rest on |
| `runner_fleet_machine_job_time` | `cloud`, `type` | `job_time` of the last VM of this kind, from [the configuration](cost.md) |
| `runner_fleet_machine_job_time_measured` | `cloud`, `type` | The same as the jobs show it: each job is compared only with itself on the machine that has had most jobs. That one is right by definition. Missing if no job ran 10 times on both |
| `runner_fleet_machine_job_time_runs` | `cloud`, `type` | How many runs that rests on |
| `runner_fleet_machine_slots_used_ratio` | `cloud`, `type` | The part of the slots that had a job while jobs ran, from 0 to 1 |
| `runner_fleet_speed_measured_timestamp_seconds` | | When all of these were calculated. While the database does not answer they stay as they were |

Prometheus has a label `job` of its own, the name of the scrape job. So the one of all metrics that begin with `runner_fleet_recent_job` is called `exported_job` there,
unless the scrape configuration has `honor_labels: true`.

`job_time` is meant for a VM with a job in each slot. On a VM that is half empty jobs are faster, so compare two machines only if their `runner_fleet_machine_slots_used_ratio` is similar. This
finds machines that are slower than the configuration says, where at least 50 runs show it:

```
runner_fleet_machine_job_time_measured / runner_fleet_machine_job_time > 1.15
  and runner_fleet_machine_job_time_runs >= 50
```

If the machine with most jobs itself becomes slower, all others seem to become faster. `runner_fleet_recent_job_run_seconds` shows which of them really changed.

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

With [`route`](route.md#what-it-does) there are more, about the places that jobs are sent to.

## An AI assistant

The MCP server has two tools, and neither changes anything: `get_fleet` returns what the page shows, with a list of what keeps jobs
waiting, and `list_decisions` returns the last lines of the log. For Claude Code:

```bash
claude mcp add --transport http runner-fleet http://runner-fleet.internal:8080/mcp
```
