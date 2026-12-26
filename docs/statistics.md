# Statistics of more than a day

The controller itself remembers 24 hours. With a PostgreSQL database it keeps every job and every VM for as long as you want:

```yaml
history:
  postgres: { url_file: /run/secrets/database-url }
  keep_days: 365 # default
```

The file has one line with the address: `postgresql://user:password@host:5432/database`, with `?sslmode=require` or whatever your server needs. It
is read again for each new connection, so the password can change.

**What the database needs:** PostgreSQL 14 or newer and a user that may create tables. The controller creates them itself, in the first schema of the user's
`search_path`. It uses at most 4 connections. A job needs about half a kilobyte, so 500 jobs a day are roughly 90 MB in a year. Several fleets can
share a database.

**It is only for statistics.** While the database does not answer, jobs and VMs go on, and the log says it once. What ended meanwhile is added later, if that is
less than a day ago. A backup is only worth as much as the statistics are to you.

**The past before the database:** the first start adds the jobs of the last 24 hours, but not on which kind of machine they ran and what they cost: only the controller knows that,
and only while the VM exists.

**Updates:** a new version brings the tables to what it needs by itself, step by step, and what is there stays. During an update, or when you go back to an older image, an older
version works with the newer tables.

A dry run writes nothing.

## What is kept

| Table | Of each |
|---|---|
| `jobs` | Job that ended: repository, workflow, name, link, result, when it ended, how long it waited and ran, whether its VM was lost and whether it was repeated |
| `vms` | VM: profile, variant, cloud, machine, zone, slots, price for an hour, when it was created and when it was last there |

Nothing else is kept: no logs of jobs, no names of people or branches. After `keep_days` the rows are deleted. You can ask the tables yourself, for example with
Grafana, but a later version may add columns.
