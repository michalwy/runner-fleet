# Trying settings before they cost anything

`runner-fleet simulate` replays a list of jobs through the same policy that the controller uses, with pretended VMs, and prints
what each combination of settings would have cost.

```console
$ runner-fleet simulate -config runner-fleet.yaml -jobs jobs.csv -slots 1,2,4 -idle-timeout 2m,5m -price 0.08
  slots  idle  for slot  max VMs  soft  jobs  VMs created  at once  VM hours  slots used  wait 50 %    95 %  longest   cost
      1    2m        0s        8     -  3000         1294        8     317.4        70 %      3m32s  15m42s   33m10s  25.39
      1    5m        0s        8     -  3000         1266        8     380.6        59 %      3m31s  15m42s   33m10s  30.45
      2    2m        0s        8     -  3000         1001        8     202.2        55 %      1m12s   6m57s   14m55s  16.18
...
```

(An invented list of jobs. It simulates one profile alone; `-profile` names it if there are several. `-max-vms`, `-soft-max-vms` and `-soft-max-wait` compare limits in the same way, and `-wait-for-slot 0,10m,forever`
how long jobs wait before a new VM that they would not fill. `-price` is the price of one VM for one hour.)

## Where the list comes from

A CSV file with the time when a job was queued and how many seconds it ran. This writes it for the runs of a repository:

```bash
repo=example/app since=2026-12-01
echo queued,seconds > jobs.csv
gh api --paginate "repos/$repo/actions/runs?created=>=$since&per_page=100" --jq '.workflow_runs[].id' |
  while read -r run; do
    gh api --paginate "repos/$repo/actions/runs/$run/jobs?per_page=100" --jq '.jobs[]
      | select(.started_at and .completed_at and .conclusion != "skipped")
      | [.created_at, (.completed_at | fromdate) - (.started_at | fromdate)] | @csv'
  done >> jobs.csv
```

GitHub returns at most 1,000 runs for one search, so take a shorter time for a busy repository.

Without `-slots`, each kind of VM in `vms` has the slots that the configuration gives it, and those of the first tier are drawn as in the real fleet. With `-slots`,
every VM has that number, and `job_time`, `price` and `choose_by` do not count.

If every kind of VM has a [`price`](cost.md), the cost comes from that without `-price`. The prices of now are not asked for.

With [variants](variants.md), `-variant fast` replays the jobs with that one. Without it the default variant counts.

To follow the jobs of today instead, use the [dry run](dry-run.md).

## What it leaves out

- A job takes as long as in the list, times the `job_time` of its VM if the configuration has one, however many jobs share the VM. With more slots the real ones get slower (see the
  measurements in [`design.md`](design.md)), so choose the machine type together with the number of slots.
- Every VM can be created, and none is taken back.
- A job that needs another one is queued at the time in the list, even if that other one had to wait longer. So long waits add up more in reality.
- The delays are fixed: 60 seconds for a VM, 12 for a runner, 45 for a deletion.
