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
      free_minutes_per_month: 1250
    - name: GitHub
      prices: { "ubuntu-*": 0.006 }
```

`elsewhere: {}` is enough for GitHub's own runners. Without `elsewhere` nobody looks, and nothing changes.

**It only looks.** These jobs are in none of the fleet's numbers, waits, costs, limits and metrics, and no decision knows them. The one exception is [`route`](route.md), which
sends jobs to these places and counts what they have.

- **`places`:** where a job runs is known by its label. In a pattern `*` stands for anything, and the first place that fits counts. GitHub's own runners are known without labels: by what GitHub
  says about the runner, and before the job has one by `ubuntu-*`, `windows-*` and `macos-*`. Give a larger runner of GitHub that has another name to `GitHub` with `labels`. What fits
  nowhere is `Other`. A job that asks [`route`](route.md) where others should run is `Route`, in a repository without `route: true`: nobody answers it there. [Machines of your own](#machines-of-your-own) can be told apart by the name of the runner.
- **`prices`:** USD for each minute, by label. A more exact pattern wins. Each job pays for all minutes that it began, as GitHub and others count. It is a price from a list: discounts
  are not in it, and [free minutes](#free-minutes) only if you say how many there are. Without a price there is no cost, and with the price 0 it is free. The prices above are examples, so look up yours.
- **`counts_as`:** how many minutes the place counts for one of the clock, by label as in `prices`; default 1. The [limits of `route`](route.md#minutes-as-the-provider-counts-them) and the [free minutes](#free-minutes) use it.
- **Public repositories:** GitHub's standard runners are free there, so their jobs have no cost, whatever the price; when you point at the dash in a list, it says so. Larger runners of GitHub are
  charged also there, and are known by their labels: those with a size like `macos-latest-xlarge`, or with a name of your own. What counts is whether the repository was public when the job ran.
- **Only the repositories of the fleet** are looked at, unless you name [others](#other-repositories). The GitHub App needs no other permission.

## Free minutes

Many providers give some minutes of each month for nothing. With `free_minutes_per_month` at a place, the jobs on these minutes are shown as **free**, and they are in no cost and no sum. What they would have cost by
`prices` is shown apart, as saved: in the table of the costs on the page about now, and in the statistics.

- **The number is what the provider really gives,** in its own minutes, so with [`counts_as`](route.md#minutes-as-the-provider-counts-them) if a larger machine counts more. It is not `max_minutes_per_month` of `route`, which
  should be lower: passing that does not mean that a job was paid. It needs [`history`](statistics.md), where the minutes of the month are kept.
- **`all`** is for a place that never charges anything, for example because it has no card of yours and lets jobs wait when its minutes are used up. It needs no `history`.
- **Which jobs are free:** all jobs there that the controller can see, in the order in which they ended, until the minutes of the month are used up. The job that passes the limit is the first one that is
  paid, with its whole price. The month begins on its first day in UTC. A machine with `counts_as: 0` takes nothing from the free minutes, so its jobs are paid.
- **It is an estimate.** Nobody knows here what other repositories of your account use, and jobs from before the controller looked are not counted. So in the month in which you begin to look, a job may be called
  free that was paid. Then set the number only when the next month begins.
- **Earlier jobs:** the setting counts for those of the last 24 hours and for all later ones. What was decided for a job stays, also when you change the number. GitHub's free jobs in public repositories take no minutes and are not
  among those saved.
- It changes only what is shown. `route` still sends jobs by its own limits.

## Machines of your own

A runner that you installed yourself often has only general labels, such as `self-hosted` and `linux`. Then its name says where a job ran:

```yaml
elsewhere:
  places:
    - name: Workshop
      runners: ["bench-*"]       # names of the runners, with the same patterns; labels work too, also both
      prices: { "*": 0 }         # it costs nothing
      icon_file: /etc/runner-fleet/icons/workshop.svg
```

- **`runners`:** the name is the one in the settings of the repository, under *Actions, Runners*. While a job waits it has no runner yet, so it is `Other` until it starts, unless one of `labels` fits.
  Jobs of the fleet and those on GitHub's own runners never count, whatever the pattern.
- **`prices`:** with `"*": 0` the lists have a dash and say that it is free. Without `prices` the cost is not known, and the page says so.
- **`icon_file`:** an SVG, PNG or WebP picture of at most 200 KB, square if possible, that you give to the controller, for example from a ConfigMap. It is shown 16 pixels wide on light and on dark
  ground. It is read at the start. If that fails, the log says why, and the place looks as without an icon. Scripts in it do not run.
- **`icon`** is the short way, instead of a file: one emoji, or one or two letters.
- **Without both,** a place named `Ubicloud` or `Sengi` has the logo of that provider, and every other place the first letter of its name.
- **Earlier jobs:** those that were `Other` get the new place after the start, also in the [database](statistics.md), with its price if they had none. The name of the runner is still known for each
  of them, but only one of the labels: the first one that is not `self-hosted`. Jobs that had another place keep it.

## Other repositories

The controller can look at repositories that do not use the fleet and cannot use it. Public ones are fine too, because nothing of the fleet runs for them.

```yaml
elsewhere:
  repositories: ["example/*"]    # owner/name, or owner/* for all that the App can see
  github:                        # an App of its own that only reads
    app_id: 654321
    private_key_file: /run/secrets/github-app-reader.pem
```

- **`owner/*`** means what the GitHub App is installed for. New repositories come by themselves within 15 minutes, and those that are archived are left out. If the App is installed for
  selected repositories only, GitHub is the place to choose them.
- **`github`:** take a second GitHub App for this. That of the fleet may administer each repository for which it is installed, so do not install it where the fleet does not work. The second one
  needs no webhook and only the repository permissions *Actions: read* and *Metadata: read*. Install it for **all repositories** of the account, those of the fleet included: the controller
  then asks for everything on this page with it, and its calls are not taken from those of the fleet. A private App can only be installed for the account that owns it.
- **Its key is still a secret:** *Actions: read* covers the logs and artifacts of private repositories too, not only the list of jobs. The controller never asks for them, but whoever has the key
  can.
- **Without `github`** the App of the fleet is used, with a token that can only read. It sees only the repositories for which it is installed.
- If the key is missing or does not work, the page and the log say so, and the fleet goes on.

## How many calls it takes

GitHub allows an App 5000 calls in an hour, and the fleet needs some of them. Questions whose answer is still the same do not count, so a quiet repository takes almost none:

- once a minute one for each repository in which a workflow run began, went on or ended;
- one every 15 minutes for each 100 repositories that the App can see, only with `repositories`. One of those in which nothing has run for a day is looked at every 5 minutes, so its next job
  is seen a little later;
- once a minute one for each workflow run in which something changed, and one after its end;
- after the start one for each workflow run of the last 24 hours, at most 100 in a minute and only while half of the calls are left. With a [database](statistics.md) only for those that ended
  since an earlier controller looked.

`max_calls_per_hour` is the limit for all of that, 100 to 3000. Besides, the controller stops asking when GitHub allows fewer than 2000 more calls in the hour (100 with an App of its own), until the next hour
begins. Then these jobs are a little old, and the fleet goes on.

Two [metrics](watching.md#metrics) show it: `runner_fleet_elsewhere_calls_total`, and `runner_fleet_github_calls_left`. In an hour without jobs the second one should fall by about as
much as the first one grows with `answer="changed"`. If it falls by those with `answer="same"` too, GitHub counts them after all, and `max_calls_per_hour` does not limit them. If another App looks, `runner_fleet_github_fleet_calls_left` has the calls of the fleet's own one.

## Where they are

- **[Now](watching.md):** the list of jobs has all jobs at first, and the choice "Fleet" for those of the fleet only. Beside it is the [choice of private or public repositories](watching.md). Those elsewhere have the sign of GitHub or the first letter of their place where the
  others have the icon of the cloud. The table of repositories has a part for them, and one line for all repositories together that cannot use the fleet. With `prices`, the
  [table of the costs](watching.md#what-it-costs) has a line for each place. Everything else on this page is about the fleet only.
- **Workflow runs without jobs:** if GitHub has not made the jobs of a run after 2 minutes, the run itself is [in that list](watching.md). It takes no other calls. The MCP server has it in `runs_without_jobs`.
- **[Statistics](statistics.md):** all jobs count at first. Choose with "Where", and compare the places in the table "By Where". On the page of one job you see how long it takes in each place
  and what it costs there. VMs, lost and unused ones, are always those of the fleet.
- The tool `get_fleet` of the [MCP server](watching.md#an-ai-assistant) has those that wait and run now, in `elsewhere`.
- With a [database](statistics.md) each one that ended is kept in it, as long as the jobs of the fleet. Without one the page about now still has those of the last 24 hours.

A job that is new or has ended is seen after a minute at most. A job that was cancelled before it had a runner is not kept.
