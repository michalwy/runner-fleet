# Statistics of more than a day

The [status page](watching.md) is about 24 hours, because the controller remembers no more. With a PostgreSQL database it keeps every job and every VM for as long
as you want, and the page **Statistics** shows them:

```yaml
history:
  postgres: { url_file: /run/secrets/database-url }
  keep_days: 365 # default
```

The file has one line with the address: `postgresql://user:password@host:5432/database`. It is read again for each new connection, so the password can change.

**Encryption:** without anything else the controller uses TLS if the server offers it, and does not check the certificate. `?sslmode=require` at the end refuses a connection without TLS.
`?sslmode=verify-full&sslrootcert=/path/ca.crt` checks the certificate too.

**A cluster of several servers:** the address has to lead to the main one. The controller refuses a server that only copies another one, and connects again when the main one moves.

**What the database needs:** PostgreSQL 14 or newer and a user that may create tables. The controller creates them itself, in the first schema of the user's
`search_path`. It uses at most 4 connections. A job needs about half a kilobyte, so 500 jobs a day are roughly 90 MB in a year. Several fleets can
share a database.

**It is only for statistics** and for the last 24 hours on [the page about now](watching.md#the-last-24-hours), which a new controller reads from it. Nothing waits for it. While the database does not answer, or the file with the address is missing or wrong, jobs and VMs go on, the page says it, and the log has the reason once. The controller tries again twice a minute. What ended meanwhile is added later, if that is
less than a day ago. A backup is only worth as much as the statistics are to you.

**The past before the database:** the first start adds the jobs of the last 24 hours, but not on which kind of machine they ran and what they cost: only the controller knows that,
and only while the VM exists.

**Updates:** a new version brings the tables to what it needs by itself, step by step, and what is there stays. During an update, or when you go back to an older image, an older
version works with the newer tables.

A dry run writes nothing.

## The page

- **Choose** the time (24 hours to a year, or this and the last week or month), a repository, a job, a kind of machine, a cloud or a result. Everything on the page follows. The choice is in the address, so you can
  send a link to it.
- **This month and last month** are those of UTC, as on the bills of the clouds, and a week begins on Monday. One that is not over is compared with the same part of the one before: on the
  10th of March at noon with the 1st of February until the 10th at noon. The help of each button has the days.
- **By job, repository or machine:** a table of all of them. A click on the title of a column sorts by it, a second one turns the order round. A click on a name leads to its own numbers.
- **A job** has the same numbers, how it does on each kind of machine, and its slowest and last runs with links to GitHub. Those that wait or run now are at the top of the last ones. Every list of jobs leads there by the name of the job. The parts of a matrix, like `test (1/4)`, count as one job.

| Number | Meaning |
|---|---|
| Ran, waited | The middle value: half of the jobs took longer. A single extreme one does not change it. Only jobs that succeeded count for the run time |
| Slowest 10 % | One of ten jobs took longer than this |
| Change | Of the run time, against as much time before, or the calendar's one before. Each job is compared only with itself on the same kind of machine, so a cheaper or a faster machine does not count as a change of the job. Less than 5 % is shown as ±0 |
| CPUs, memory | [What a job used](watching.md#what-a-job-used), only if it is known. In the table by job: the middle value of the processors that a run kept busy, and the memory that one of twenty runs exceeds. Only runs that succeeded count |
| VM lost | The VM was taken away while the job ran. This is also a result to choose |
| Cost | An estimate, not the bill: [how](watching.md#what-it-costs) |
| Saved | What the jobs on [free minutes](elsewhere.md#free-minutes) of a place outside the fleet would have cost. It is in no cost. Only there if the configuration has such minutes |
| Unused | What the VMs cost beyond the jobs: empty slots, and the time before, between and after jobs. Not shown for a part of the jobs, because VMs belong to all of them |
| Job time | Of a machine: how long the same jobs take on it, compared with the machine of the fleet that has most jobs. Next to it is `job_time` from the configuration. If they differ much, change it: [choice by cost](cost.md) |

The table **"VMs of the profiles"** has a line for each kind of machine of each profile: how many VMs were created and taken away, how often there was no capacity, how long they were
there, their jobs and what they cost. The columns are [those of the status page](watching.md#what-the-machines-of-a-profile-did), and a click on one sorts by it. A choice of a cloud or a machine
counts here too. With a choice of a repository, a job or a result the table is not there, because VMs belong to all jobs.

Days are those of UTC. The page is new every minute, or as often as you choose at the top right. Each time costs a few queries of the database, so 30 seconds is the shortest.

## What is kept

| Table | Of each |
|---|---|
| `jobs` | Job that ended: repository, workflow, name, link, result, when it ended, how long it waited and ran, whether its VM was lost, whether it was repeated, and [what it used](watching.md#what-a-job-used) |
| `vms` | VM: profile, variant, cloud, machine, zone, slots, price for an hour, when it was created and when it was last there, and when the cloud took it back |
| `refused` | VM that was wanted, but the cloud had no capacity: profile, variant, cloud, machine, zone and when |
| `elsewhere` | Job that ended [outside the fleet](elsewhere.md), if the controller looks at them: the same, its place, its label, what it cost by the price list, whether it was free, and whether it ran on free minutes. In both cases its cost is what it would have been |
| `elsewhere_read` | Repository: until when its workflow runs were read |
| `spot_prices` | Change of the price of a kind of Spot VM, only at clouds that do not tell their [earlier prices](cost.md#earlier-prices): cloud, machine, zone, when it was read first, and the price without `extra_price` |
| `answers` | Workflow run that asked [`route`](route.md): when, and for each name in its question the kind, the place, the label and the number of jobs |

Both tables of jobs have what the job ran for too: GitHub's name of the event, the branch or tag, and the number of the pull request.

Nothing else is kept: no logs of jobs and no names of people. After `keep_days` the rows are deleted, except the last price of each kind of VM. You can ask the tables yourself, for example with
Grafana, but a later version may add columns.

Which VMs were taken back and which were refused is known since the first start of a version that saves it. The table `history_steps` has the time, as step 5.
