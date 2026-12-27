# Jobs outside the fleet

Often not all jobs of a repository run in the fleet: some stay on GitHub's own runners, others go to another provider. With this setting the controller
looks at them too, so that there is one picture of everything:

```yaml
elsewhere:
  max_calls_per_hour: 1000 # default
  places:
    - name: Ubicloud
      labels: ["ubicloud*"]
      prices: { ubicloud-standard-2: 0.001, ubicloud-standard-4: 0.002 }
    - name: GitHub
      prices: { "ubuntu-*": 0.006 }
```

`elsewhere: {}` is enough for GitHub's own runners. Without `elsewhere` nobody looks, and nothing changes.

**It only looks.** These jobs are in none of the fleet's numbers, waits, costs, limits and metrics, and no decision knows them.

- **`places`:** where a job runs is known by its label. In a pattern `*` stands for anything, and the first place that fits counts. GitHub's own runners are known without labels: by what GitHub
  says about the runner, and before the job has one by `ubuntu-*`, `windows-*` and `macos-*`. Give a larger runner of GitHub that has another name to `GitHub` with `labels`. What fits
  nowhere is `Other`.
- **`prices`:** USD for each minute, by label. A more exact pattern wins. Each job pays for all minutes that it began, as GitHub and others count. It is a price from a list: free
  minutes and discounts are not in it. Without a price there is no cost. The prices above are examples, so look up yours.
- **Only the repositories of the configuration** are looked at. The GitHub App needs no other permission.

## How many calls it takes

GitHub allows an App 5000 calls in an hour, and the fleet needs some of them. Questions whose answer is still the same do not count, so a quiet repository takes almost none:

- once a minute one for each repository in which a workflow run began, went on or ended;
- once a minute one for each workflow run in which something changed, and one after its end;
- after the start one for each workflow run of the last 24 hours, at most 100 in a minute and only while half of the calls are left. With a [database](statistics.md) only for those that ended
  since an earlier controller looked.

`max_calls_per_hour` is the limit for all of that, 100 to 3000. Besides, the controller stops asking when GitHub allows fewer than 2000 more calls in the hour, until the next hour
begins. Then these jobs are a little old, and the fleet goes on.

## Where they are

- The tool `get_fleet` of the [MCP server](watching.md#an-ai-assistant) has those that wait and run now, in `elsewhere`.
- With a [database](statistics.md) each one that ended is kept in it, as long as the jobs of the fleet.

A job that is new or has ended is seen after a minute at most. A job that was cancelled before it had a runner is not kept.
