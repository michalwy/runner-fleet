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

- **A kind** is a list of places. A job goes to the first one that has room. The last one must have no limit, because the jobs go there when all others are full. `profile` is one of the fleet, and
  `place` is one of [`elsewhere.places`](elsewhere.md), or `GitHub`.
- **`max_minutes_per_month`** is for all jobs at that place that the controller can see, whoever sent them, also in the repositories of `elsewhere.repositories`. A minute that began counts, as the
  providers count it. The month begins on its first day in UTC. It needs `elsewhere` and `history`.
- **`max_jobs`** is how many jobs may wait and run there at once. It needs `elsewhere`. For a profile it needs nothing, so with the fleet first and `max_jobs` for it only what is too much goes elsewhere.
- The GitHub App needs [no other permission](setup.md#3-github-app).

**Set the limits below what is free,** for example at 80 %. A job counts as 10 minutes until it has ended, or as long as it has run if that is more. So long jobs can go over a limit, and nobody else knows
what other repositories of your account use. The minutes are those of the clock: what a provider counts twice, such as Windows or a larger machine, counts once here. The hard limit is the budget at the
provider: set it so that nothing is paid that you do not want.

**In the first month the count is too low,** because the controller knows only the jobs since `elsewhere` and `history` are on. If free minutes were used before that, set `max_minutes_per_month: 1` until the month
ends. Then no job goes there, because each needs room for 10 minutes.

**If the use is not known, a place with a limit gets no job,** and the next one does: right after a start, when GitHub did not let the controller read the jobs for 30 minutes, or when the history did
not answer for most of a day.

## Another provider

A provider that takes jobs by a label of its own needs only configuration, and no workflow changes. For example [Avrea](https://docs.avrea.com/runners/), as an addition to the settings above:

```yaml
route:
  kinds:
    test:
      - { place: Avrea, runs_on: avrea-ubuntu-24.04-2-vcpu }
      - { profile: fleet }
  limits:
    - { place: Avrea, max_minutes_per_month: 2400, max_jobs: 10 }
elsewhere:
  places:
    - { name: Avrea, labels: ["avrea*"], prices: { "avrea-ubuntu-*-2-vcpu": 0.004 } }
```

First set up the provider for the repository, usually by installing its GitHub App. A job with a label that nobody serves waits until GitHub cancels it.

**Free credit in money is not free minutes.** Avrea gives 12 USD a month ([December 2026](https://avrea.com/pricing)): 3000 minutes with 2 CPUs, but only 1500 with 4. The limit counts minutes, so set it for the
largest machine that you use there. Look up what happens when the credit is used up: [without a payment method](https://docs.avrea.com/billing/) Avrea starts no more jobs, and with one you pay.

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

Each line of `jobs` has a name of your choice and a kind. `* 3` is for a matrix with three parts, which gets a list. A line that has no answer, such as an unknown kind, fails the route job and says why.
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

The log has a line for each answer. The tool `get_fleet` of the [MCP server](watching.md#an-ai-assistant) has the places in `route`, and these [metrics](watching.md#metrics) are there only with `route`:

| Metric | What it says |
|---|---|
| `runner_fleet_route_jobs_sent_total` | Jobs since the start, by place |
| `runner_fleet_route_failed_answers_total` | Workflows that asked in a way that has no answer |
| `runner_fleet_route_minutes`, `runner_fleet_route_minutes_limit` | Minutes of this month and `max_minutes_per_month` |
| `runner_fleet_route_jobs`, `runner_fleet_route_jobs_limit` | Jobs now and `max_jobs` |
| `runner_fleet_route_limit_unknown` | 1 while a limit cannot be checked, so that no job goes there |

They have the labels `place` and `fleet`, which is `true` for a profile. At GitHub each repository with `route: true` has two runners named `example-route-…` that wait for the next question.
