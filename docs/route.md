# Sending jobs where there is room

A workflow can ask the controller where its jobs should run: on free minutes of GitHub or of another provider first, and in the fleet when these are used
up. The places, their order and their limits are in the configuration, so a new provider changes no workflow. It is off by default.

GitHub cannot change the label of a job that waits already. So the workflow has a small first job that asks, and the labels of the others come from its answer. **The controller answers that job
itself, without a machine.** It takes no slot and no minutes, and usually a few seconds.

## Configuration

```yaml
repositories:
  - { name: example/app, profiles: [fleet, fleet-release], route: true } # only its workflows may ask

route:
  label: fleet-route # in runs-on of the job that asks
  kinds: # of jobs, each with its places in order
    test:
      - { place: GitHub, runs_on: ubuntu-24.04 }
      - { place: Ubicloud, runs_on: ubicloud-standard-2 }
      - { profile: fleet }
    release:
      - { place: Ubicloud, runs_on: ubicloud-standard-2 }
      - { profile: fleet-release }
  limits:
    - { place: GitHub, max_minutes_per_month: 1600, max_jobs: 10 }
    - { place: Ubicloud, max_minutes_per_month: 1000 }

elsewhere: # counts the jobs at these places
  places:
    - { name: Ubicloud, labels: ["ubicloud*"] }
history: # keeps the minutes of the month
  postgres: { url_file: /run/secrets/database-url }
```

- **A kind** is a list of places. A job goes to the first one that has room. The last one must have no limit, because the jobs go there when all others are full, or [`paid: true`](#paid-minutes-when-the-free-ones-are-used-up). `profile` is one of the fleet, and
  `place` is one of [`elsewhere.places`](elsewhere.md), or `GitHub`.
- **`max_minutes_per_month`** is for all jobs at that place that the controller can see, whoever sent them, also in the repositories of `elsewhere.repositories`. A minute that began counts, as the
  providers count it, and [some count for more](#minutes-as-the-provider-counts-them). The month begins on its first day in UTC. It needs `elsewhere` and `history`.
- **`max_jobs`** is how many jobs may wait and run there at once. It needs `elsewhere`. For a profile it needs nothing, so with the fleet first and `max_jobs` for it only what is too much goes elsewhere.
- The GitHub App needs [no other permission](setup.md#3-github-app).

### A kind for some repositories only

Every repository with `route: true` may use every kind, so it needs the profiles of all of them. A kind for releases or for large machines can be for some repositories only. It is then a mapping, with its places below `places`:

```yaml
repositories:
  - { name: example/app, profiles: [fleet, fleet-release], route: true }
  - { name: example/api, profiles: [fleet], route: true } # fleet-release stays closed for it

route:
  kinds:
    test: [{ profile: fleet }]
    release:
      repositories: [example/app] # default: all with route: true
      places: [{ profile: fleet-release }]
```

- **A repository needs the profiles of the kinds that it may use,** and no others.
- **If another one asks with this kind, its route job fails at once** and says so, as with an unknown kind. None of the jobs in that question gets a label.
- **The list decides about the answer, and not about where a workflow can run.** A workflow can still write a label into `runs-on` without asking. What protects a profile is that it is not in the `profiles` of the repository: then the fleet
  takes no jobs with this label from there. A label of GitHub or of another provider works wherever that provider serves the repository, whatever stands here. And everybody who can
  change the workflows of a repository in the list can use the kind.

### Places side by side

A list inside the list is one position in the order. Its places share the jobs, and the next position gets one only when none of them has room. So each kind says for itself which places are equal, in the same form as
tiers of VMs in `vms`:

```yaml
    test:
      - [{ place: GitHub, runs_on: ubuntu-24.04 }, { place: Ubicloud, runs_on: ubicloud-standard-2 }]
      - { profile: fleet }
```

The next job goes to the one that has used the smaller part of its limit, so both are used up at about the same time. With 1600 and 1000 minutes GitHub gets about 8 of 13 jobs. If one of them has used much more than the
other, the other one gets the jobs until they are even, or until it has its `max_jobs`. `max_jobs` does not change the shares, but a place without `max_minutes_per_month` is
compared by it. Each of these places needs a limit.

**Set the limits below what is free,** for example at 80 %. What is really free is [`free_minutes_per_month`](elsewhere.md#free-minutes), which is only for the costs that are shown. A job counts as 10 minutes until it has ended, or as long as it has run if that is more. So long jobs can go over a limit, and nobody else knows
what other repositories of your account use. The hard limit is the budget at the
provider: set it so that nothing is paid that you do not want.

### Paid minutes when the free ones are used up

Some jobs must stay at one provider, for example because they have keys that no other one may see. With `paid: true` a place gets jobs of this kind also when its `max_minutes_per_month` is reached. It is off by default,
and only the configuration can allow it: a workflow names a kind and cannot ask for paid minutes.

```yaml
    sensitive:
      - { place: GitHub, runs_on: ubuntu-24.04 }
      - { place: Ubicloud, runs_on: ubicloud-standard-2, paid: true }
```

**All free minutes go first.** These jobs run at GitHub, then on the free minutes of Ubicloud, and are paid at Ubicloud only when both are used up. To use Ubicloud's free minutes before GitHub's, name it twice: first without
`paid`, and last with it.

- It is only for the last position of a kind, because no job would get to those behind it. The place needs `max_minutes_per_month`, and a profile cannot have it.
- **`max_jobs` does not lead to paid minutes.** If a place has minutes left and only too many jobs at the moment, a kind with `paid` sends the job there all the same, and it may wait there for a runner. For this kind `max_jobs`
  is then not kept. Kinds without `paid` go on to the next place, as always. A limit with `max_jobs` alone, such as that of a profile, says nothing about free minutes, so what is too much there goes on to the next place.
- **If the use is not known,** such as in the first minutes after a start, these jobs go to the place with `paid`. They may then be paid although free minutes are left.
- **The other kinds stay on free minutes.** All jobs at a place count for its one limit, the paid ones too. So when it is reached, only kinds with `paid` still go there, and what they use before that is not left for the others.
- **Past the limit does not yet mean paid,** because the limit should be below what is really free. The page says "may be paid". Which jobs were paid is in the costs, if you set
  [`free_minutes_per_month`](elsewhere.md#free-minutes).
- Nothing here limits what is paid. The budget at the provider does.

### Minutes as the provider counts them

Many providers count a minute on a larger machine more than once, or count the minutes of each CPU. Say so once at the place, and it holds for all kinds of jobs and for all jobs there:

```yaml
elsewhere:
  places:
    - name: Ubicloud
      labels: ["ubicloud*"]
      counts_as: { "*-4": 2, "*-8": 4 } # a minute on ubicloud-standard-4 counts as 2; all others as 1
```

- `max_minutes_per_month` is then in the minutes of the provider. If it gives 1250 minutes with 2 CPUs, 1000 is still 80 %, whatever machines you use.
- **Minutes of a CPU:** give each label its number of CPUs, such as `{ "*-2": 2, "*-4": 4 }`, and the limit in minutes of a CPU.
- **Credit in money:** take the cheapest machine as 1, the others by their price, and divide the credit by the price of the cheapest one.
- With `0` a machine takes nothing from the free minutes and does not stop at the limit. Do not use it for one that is always paid: a job there costs money however much is free.
- A more exact pattern wins, as in `prices`. The setting also counts for the jobs of this month that ended before you set it. Costs and statistics know it only for the [free minutes](elsewhere.md#free-minutes).

**In the first month the count is too low,** because the controller knows only the jobs since `elsewhere` and `history` are on. If free minutes were used before that, set `max_minutes_per_month: 1` until the month
ends. Then no job goes there, because each needs room for 10 minutes.

**If the use is not known, a place with a limit gets no job**, unless it has `paid: true`, and the next one does: right after a start, when GitHub did not let the controller read the jobs for 30 minutes, or when the history did
not answer for most of a day.

## Workflow

```yaml
jobs:
  route:
    uses: michalwy/runner-fleet/.github/workflows/route.yml@main # better: the full SHA of a commit
    with:
      jobs: |
        build: test
        e2e: test * 3
        publish: release
  build:
    needs: route
    runs-on: ${{ fromJSON(needs.route.outputs.runs-on).build }}
    steps: [...]
  e2e:
    needs: [route, build]
    strategy: { matrix: { part: [1, 2, 3] } }
    runs-on: ${{ fromJSON(needs.route.outputs.runs-on).e2e[strategy.job-index] }}
    steps: [...]
  publish:
    needs: [route, e2e]
    runs-on: ${{ fromJSON(needs.route.outputs.runs-on).publish }}
    steps: [...]
```

Each line of `jobs` has a name of your choice and a kind. `* 3` is for a matrix with three parts, which gets a list. The name of the job itself is best, because [the page](#the-flow-of-a-job) then knows its kind for sure. A line that has no answer, such as one with an unknown kind or with one that is [not for this repository](#a-kind-for-some-repositories-only), fails the route job and says why.
With another `route.label`, give the same one to the workflow as `label`.

**A job has to run at each of its places:** they have other software, other caches and another number of CPUs.

- **Make the route job a required check,** `route / route` with the names above. If it fails, GitHub skips the jobs behind it, and
  [counts a skipped job as passed](https://docs.github.com/en/actions/how-tos/write-workflows/choose-when-workflows-run/control-jobs-with-conditions), also one that is required. A pull request could then be
  merged without its tests. A last job with `if: always()` that fails unless all others succeeded, and is required, does the same.
- **Or let the jobs run elsewhere if it fails.** Then it need not be required, and a wrong line in `jobs` stops nobody:

  ```yaml
  build:
    needs: route
    if: ${{ !cancelled() }}
    runs-on: ${{ fromJSON(needs.route.outputs.runs-on || '{"build":"ubuntu-latest"}').build }}
  ```

  With this `if` a job also runs when another job that it needs has failed, so ask for the result of that one too: `!cancelled() && needs.build.result == 'success'`. This is for a route job that fails, not for
  one that waits.
- **Without a controller** the route job waits, and so does the workflow, also while GitHub and others still have free minutes. After
  [24 hours](https://docs.github.com/en/actions/reference/limits) GitHub cancels it. If jobs must go on, for example those that repair the fleet, take the label from a variable:
  `label: ${{ vars.CI_ROUTE || 'fleet-route' }}`. Set the variable to `ubuntu-latest`, or to the label of another provider, while no controller works, by hand or by a program that watches `runner_fleet_active`.
  An ordinary runner then takes the route job, and its step names `reserve` (default `ubuntu-latest`) for all jobs. This takes a minute of that runner. A route job that waits already keeps its label: cancel that run and
  start it again.
- **Repeating:** "Re-run failed jobs" keeps the answer, so a job goes to the same place again. "Re-run all jobs" asks anew.
- **Used up all the same?** A place that refuses a job lets it fail or wait. The controller does not move it. Lower the limit and repeat all jobs.
- **A public repository** gets no answer, as it gets no VM.

## What it does

**The page of the fleet shows where new jobs go now,** in a block above the jobs that is there only with `route`. Each kind of job has its own way from left to right. Kinds with exactly the same way share one. A frame is one position in the order, with its places below each other: more than one if they are [side by side](#places-side-by-side), so that they share the jobs. The arrow leads to the frame that gets jobs when the one before it is full.

| Above a frame | Meaning |
|---|---|
| **Jobs go here now**, in green | It is the first one in which a place has room |
| **When it is full**, **When those are full** | It gets jobs only when the frame before it is full |
| **Full** | None of its places has room |
| **Just started** | The controller still counts what is used, so these places get no job. This usually takes about 2 minutes |
| **Skipped** | The limit of a place cannot be checked, and no other one there has room. Point at the place to see why |

A place shows the minutes that all jobs there used this month, or the jobs that are there now: the limit that is used more. A profile without a limit has the number of its jobs that wait or run. In amber it says why it gets no job:

- `full until 1 Jan`: `max_minutes_per_month` has no room for 10 more minutes. The month begins anew on that day in UTC.
- `10 of 10 jobs`: it has `max_jobs` jobs.
- `use not known`: see "Skipped".

At a place with [`paid: true`](#paid-minutes-when-the-free-ones-are-used-up) it says `then paid` while its limits have room, and `may be paid` after that. `more may wait` means that it has `max_jobs` jobs and gets more all the same, because
free minutes are left. "Free minutes" names the kinds of jobs that still go to a place that is used up.

"No new VMs" at a profile means that jobs still go there, but the VM hours of the day are used up, so they may wait long. Point at a place to see the use of all its limits, and how many jobs were sent there since the controller started. The minutes can be above
a limit that was set later, or because a job took longer than thought. With `counts_as` they are not those of the clock. Point at the title to see whose workflows may ask, and at the name of a kind to see if it is only for some of them. The jobs of all other workflows go where their own `runs-on` says, whatever stands here.

**Beside it is what is left of the free minutes** of this month, with each place that has `max_minutes_per_month` once, however many kinds of jobs use it. Beside the bar is the part of the limit that is used, in percent and rounded down. What is left is up to this limit, and not up to what the provider gives, which should be more.
From the fourth day of the month on, it also says when the minutes will be used up if the rest of the month is like the part that has passed. That is an estimate. It is amber if less than 10 minutes are left, which is too few for a job.

### The flow of a job

The list of jobs has the column "Flow" with the kind of each job, as above its way in "Where new jobs go". Point at it, or tap it, to see the places of this flow in order, as they are configured now, with the one where the job went marked. GitHub does not say which job has which name in the input `jobs`,
so the controller looks at where it sent each kind of job of that workflow run:

- **A line with the name of the job settles it,** also if several kinds have the same places. Capital letters, spaces and signs do not matter, so `unit-tests: test` is for "Unit tests". A job without `name` has the name of
  its key, as in the example above. For a matrix only what is before the brackets counts, and for a reusable workflow what is before the slash.
- Otherwise it is one of the jobs that were sent to the place where it is, without those that were found by their names. If these have different kinds, the list says `build or test`.
- There is a dash if the workflow did not ask, if the job is where no job of the answer was sent, or if more jobs are there than were sent, so that some did not ask.

With [`history`](statistics.md) a new controller knows the answers of the one before it. Without it, and for jobs from before the version that saves them, there is a dash.

The log has a line for each answer. The tool `get_fleet` of the [MCP server](watching.md#an-ai-assistant) has the places in `route` too, and where the next job of each kind goes, and these [metrics](watching.md#metrics) are there only with `route`:

| Metric | What it says |
|---|---|
| `runner_fleet_route_jobs_sent_total` | Jobs since the start, by place |
| `runner_fleet_route_failed_answers_total` | Workflows that asked in a way that has no answer |
| `runner_fleet_route_minutes`, `runner_fleet_route_minutes_limit` | Minutes of this month and `max_minutes_per_month` |
| `runner_fleet_route_jobs`, `runner_fleet_route_jobs_limit` | Jobs now and `max_jobs` |
| `runner_fleet_route_limit_unknown` | 1 while a limit cannot be checked, so that no job goes there |

They have the labels `place` and `fleet`, which is `true` for a profile. At GitHub each repository with `route: true` has two runners named `example-route-…` that wait for the next question.
