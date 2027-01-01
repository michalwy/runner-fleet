# runner-fleet: design

Status: **draft**. Milestone 1 is built and in real use since December 2026. Milestones 2 and 3 are being built. Section 10 has the
measurements of the trial (milestone 0) and of the first real job. A point marked *to verify* is still an assumption.

## 1. What it is

An autoscaler for self-hosted GitHub Actions runners. It creates cloud VMs when jobs wait, runs **several jobs side by
side on one VM**, keeps a VM while there is work for it, and deletes it when there is none.

It is for a person or a small team with private repositories whose CI is bursty: nothing for hours, then thirty jobs at
once. Hosted runners are billed per job minute. A cloud VM billed by the second is cheaper, above all a Spot VM, but only
if it is shared, reused and reliably deleted.

### Goals

1. Scale to zero. No job, no VM, no cost except the controller, which is one small container.
2. Pack jobs on VMs and reuse a VM for the next job instead of starting a new one.
3. Spot VMs by default, with lost jobs run again automatically. Ordinary VMs for the jobs that must not be interrupted.
4. A hard limit on cost: a maximum number of VMs, and no VM that outlives the controller unnoticed.
5. Nothing listens on the internet. No webhooks, no open port on the VMs.
6. Works for repositories of a **personal account**, where every runner belongs to one repository.

### Not goals

- Public repositories. Anyone could run code on the VMs through a pull request. The controller refuses them.
- Kubernetes as the place where jobs run ([ARC](https://github.com/actions/actions-runner-controller) does that), Windows, macOS, GPUs.
- Isolation between parties that do not trust each other. Jobs on one VM share a kernel (section 7).
- Its own caches. `actions/cache` and registry caches keep working.

### Existing tools

We looked in December 2026 and found none that packs jobs on Google Cloud VMs and repeats jobs lost to Spot.

| Tool | What is missing for these goals |
|---|---|
| [GARM](https://github.com/cloudbase/garm) | One VM per runner; limits per pool, not across repositories; its Google provider documents no Spot option |
| [ARC](https://github.com/actions/actions-runner-controller) | Needs a Kubernetes cluster that scales its nodes to zero |
| [terraform-aws-github-runners](https://github.com/cloudandthings/terraform-aws-github-runners) | Several runners per VM, but AWS only |
| [runscaler](https://pkg.go.dev/github.com/ysya/runscaler) | Containers on machines that already exist |

## 2. Overview

```
GitHub ◄── long poll per scale set: "3 jobs wait" ──  controller (one container, holds all keys)
       ── one-job runner configuration ──────────►      │        ▲
          ▲                                             │ orders │ reports     through the cloud's API,
          │                                             ▼        │             never a direct connection
          │                                     ┌─ VM ───────────────────────────────┐
          └── each runner fetches its job ──────│ agent ─ starts ─► job container 1  │
                                                │                   job container 2  │
                                                └────────────────────────────────────┘
```

| Part | Task | Holds |
|---|---|---|
| **Controller** | Learns the demand from GitHub, decides, creates and deletes VMs, creates runners, repeats lost jobs | GitHub App key, cloud identity |
| **Agent** | Small program on every VM: starts and removes job containers, reports free slots | Nothing but the one-job configurations it is given |
| **Job image** | The container a job runs in: the official runner plus its own Docker daemon | Nothing |
| **VM image** | Ubuntu with Docker, Sysbox, the agent and the job image already on it | Nothing |

Language: **Go**. GitHub's own client for scale sets is Go, and the controller and the agent become one static binary each.

## 3. How jobs arrive: scale sets

GitHub hands jobs only to runners that are registered; it does not create machines. We use
[runner scale sets](https://github.com/actions/scaleset), the interface behind ARC:

- The controller keeps one long poll open per scale set. GitHub answers with statistics; `TotalAssignedJobs` is the number
  of runners that scale set needs. Scaling uses this number only, because job messages can be truncated.
- For each missing runner the controller asks for a just-in-time configuration: good for one job, then the runner is gone. It
  has about 4 KB.
- The message that a job **started** can be up to 50 seconds late, because it does not end a waiting long poll. The controller
  learns from the agent which runners are busy, and from GitHub how many it needs.
- The name of the scale set is the label in `runs-on`. **One scale set per repository and profile** (section 5), e.g.
  `fleet` and `fleet-release` in each repository.
- The messages do not say when a job was queued: that field is always empty. They say when the scale set got the job, but that is later if there was
  no room. So for each run in which a job started the controller asks the REST API, for the status only. After three more tries it takes the
  time from the message.
- GitHub decides which waiting job of the scale set a free runner gets. The controller decides how many runners exist and where.

GitHub gives a job to a runner at any moment, so "this runner is idle" may be wrong a second later. Before the controller deletes
a VM it therefore **removes the VM's runners from GitHub**, which GitHub refuses for a runner with a job. Only then the VM goes.

GitHub allows one listener for each scale set. That is also the lock between two controllers:

- A controller starts only when nobody else has **any** of its scale sets. If somebody has one, it gives the others back, waits some
  seconds and tries again. Until then it does not even look at the VMs. It asks for the first scale set of the configuration alone
  and for the others after that, so of two controllers that start together one is clearly first.
- A scale set that fails for another reason must not stop the whole fleet. After 4 minutes the controller starts without it and keeps
  trying. If the GitHub App is not installed for a repository, or if it is public, nobody waits for it.
- If somebody else has a scale set later, the controller ends with an error and has to be started again, because what it knows is old. As
  long as it has another session, it first waits 2 minutes: it may be its own session that GitHub has not closed yet. This is shorter
  than the 4 minutes above, so there are never two at work.
- While a scale set has no session, its last number is old. Its runners stay, but it gets no new ones.

- A session that is given up while GitHub still opens it is awaited and then closed. GitHub makes it all the same, and nobody else could close it: it would
  be in the way of the next attempt, which would leave others behind, and so on without an end. This happened once in real use.
- While a controller waits, its status page says for which scale set, and does not blame the limit of VM hours, of which it knows nothing yet.

*To verify:* how long GitHub keeps the session of a controller that crashed; until then the next one waits.

A number that is too high would create VMs for nothing, again and again. If GitHub still wants runners but has sent no news for 10
minutes, the controller opens a new session, which starts with fresh numbers.

The client is a public preview, so it stays behind our own interface (`internal/github`). The fallback, asking the REST API
which jobs wait, is known to work.

**How long GitHub waits.** A job that no runner picks up is withdrawn after 5 minutes and assigned again at once. We saw two
withdrawals; the third assignment stayed for the half hour that we watched. A runner that came after the first withdrawal still
got the job. A VM with a runner was ready after 80 to 90 seconds, installation included, so the controller reports its real
capacity and needs no trick.

**Capacity 0 works as a brake.** The job stays queued at GitHub, and is assigned within a second once the controller reports
room. For that the controller breaks off its waiting long poll. It uses this at `max_vms` (not with a soft limit, section 4), at the daily limit and for a paused
repository.

## 4. Decisions: the policy

The policy is **one pure function**: state and time in, a list of actions out. No network, no clock of its own. The same
function runs in production, in tests and in the simulator (section 9).

On every change, and at least every 15 seconds:

1. **Place.** While jobs lack a runner and a slot is free, start a runner on the **fullest** VM that still has room, so that
   the others can empty and go.
2. **Create.** If waiting jobs exceed the free slots plus the slots of VMs that are starting, create VMs, up to `max_vms`. With `wait_for_slot`, jobs that would
   not fill the new VM wait first (below).
3. **Share.** If there are more jobs than slots, the repository with the higher `priority` goes first, then the one that has
   waited longest since its last runner. All decisions for jobs are made in this order, one job after the other.
4. **Drain.** A VM older than `max_age` gets no new job.
5. **Delete.** A VM without a job for `idle_timeout` is deleted. It is not stopped: a stopped VM started no faster in our
   test, and its disk costs money. A drained VM goes as soon as its last job is done, a VM whose agent has not reported within
   5 minutes at once.

What makes these rules safe:

- **A VM with a job is never deleted.** While jobs wait, a VM whose runner was started less than 5 minutes ago stays too, because
  that runner is about to get one.
- **Every VM counts for the limits until it is gone**, also while it starts and while it is being deleted.
- **The daily limit stops new VMs only.** Those that exist go on, for `max_age` at most, and so the hours can go above it.
- **A lost job needs no new runner.** GitHub counts it as running for almost 10 more minutes, so the policy subtracts it.
- A job that is done is sometimes still in GitHub's number, and then a runner too many starts. It does no harm: it takes the next
  job, and does not keep its VM alive.

**Slots, not CPUs, in the first version.** A profile says how many jobs fit on its VM. Each job has a memory limit and may
use all CPUs that are free.

**VMs of different sizes.** A candidate can have its own number of slots, and its own memory for each job and for Docker's data; without them
those of the variant count. The number is a decision of whoever measured the machine, and never derived from its CPUs.

- A new VM counts with the slots of the candidate that was drawn. If it can only come when another VM is gone, nobody knows yet which one it will be, so
  it counts as the largest that is possible, and no more VMs than needed make room.
- With `wait_for_slot`, "fill a new VM" (below) means one of the candidates whose turn it is: those with more slots than jobs wait are not drawn then. If none is
  left, the jobs wait. A later tier does not come because its VMs are smaller.
- The fullest VM is the one with the most runners, whatever its size, because it is the last one to empty.
- `max_vms`, `soft_max_vms` and sharing between profiles count VMs, not slots. GitHub is told `max_vms` times the slots of the largest candidate.
- The slots are in the orders of the VM, beside the memory that it was made for. So a VM keeps them after a restart, also when the configuration has changed.

**Waiting for a slot instead of a new VM, if wanted.** A VM for one job often outlives its neighbours half empty: a short and a long job
share a VM, another long one comes and gets its own, the short one ends, and two VMs go on with one job each. With `wait_for_slot` in
a profile, the third job waits for the slot of the short one. It costs waiting time and saves VM hours, so it is off by default. The rules:

- The first VM of a profile never waits. Neither does one that the waiting jobs of all its repositories fill together.
- Jobs wait only while the profile has a VM that will have room: one that starts, or one that works and still gets new runners. A VM that is too old,
  broken, of another variant, or that makes room for another profile does not count. So `forever` is safe: when the last such VM stops
  counting, the job gets a new one.
- Otherwise the wait ends after `wait_for_slot`, counted from when the job was assigned without finding a slot. GitHub only says how many jobs there are, so
  the controller counts the oldest one first. A job that GitHub withdraws and assigns again within a minute (section 3) goes on waiting.
- **A restart does not begin the wait anew.** The REST API says since when each job is queued, and the controller asks it while jobs wait (section 8). An age only
  gets older by that. If the API does not answer, the wait counts from the start of the controller.
- With `forever`, a job can wait as long as the longest job on the VMs takes. Whoever has jobs of hours next to urgent ones sets a time, or gives
  the urgent ones a profile of their own.

**A soft limit, if wanted.** A low `max_vms` saves most, because VMs behind a long queue are always full, but then the queue has no end. With
`soft_max_vms`, a VM of a variant from that number on is only for a job that has waited for `soft_max_wait`; `max_vms` stays the hard limit. The queue is long
then, so that VM is full at once and wastes hardly anything.

- Every job that has waited long enough may get a VM, so a long queue can bring several at once. Adding one after the other saved hardly more in the simulator, and jobs waited
  longer.
- **It counts for each variant by itself**: only the VMs of that variant, those included that go. The value below `limits` is for every variant; a variant, or a
  profile without variants, can have its own. VMs of another profile can never take the job, so waiting for them would save nothing: the same VM would come later.
  After a switch, the VMs of the variant before finish their jobs beside the new ones. The hard limits hold for all together. While it is not
  known which variant was chosen, all VMs of the profile count, because all of them get jobs.
- A job waits only while its profile has a VM that will have room, as with `wait_for_slot`.
- `wait_for_slot` still holds: a job that has waited long enough but would not fill the new VM goes on waiting for a slot.
- The wait counts from when GitHub assigns the job, or from when it was queued as soon as the REST API has said that. So the controller reports a capacity of 1000 instead of `max_vms` times the slots; otherwise the
  jobs that GitHub keeps back would begin to wait only when it is their turn.

**A new VM for each job, if wanted.** With `reuse: false` in a profile, a VM gets one runner in its life, and goes as soon as that runner is gone. The rules:

- It needs `slots: 1` for every kind of VM of the profile, and the configuration is refused otherwise: jobs beside each other would share a kernel all the same.
- **What counts is the runner, not the job.** A job can begin and end between two reports, so "this runner had no job" may be wrong. A VM whose runner is gone is
  never used again, whatever that runner did. The orders of the VM say so, and until they do they still name that runner. So a restart does not forget it.
- Waiting for a slot would save nothing. `wait_for_slot` and the soft limit do not count for such a profile; `max_vms`, the daily limit and priorities do.
- `idle_timeout` is only for a VM whose job never came, for example because it was cancelled. Its runner is not taken back for a job of another repository, because
  the VM could not be used after that.
- A runner that ends without a job makes its VM count as broken at once, so that its candidate is left alone for a while. Elsewhere the agent says that after three of them, and here there is
  only one.
- At `max_vms`, the next job waits until a VM is deleted and the new one has started.
- Repeating lost jobs is independent of it, and `max_retries: 0` turns that off. A repeated job gets a new VM too.
- When it is turned on for a fleet that runs, a VM that was used before gets no new runner. If it has a runner that waits already, that one may still take a job.

**Docker's data in memory, if wanted.** Installing packages and unpacking images write many small files, and disks that are reached
over the network are slow at that. With `docker_memory` the images and containers of a job's own Docker live in memory instead, up to
that size. It is a part of the job's memory limit, so `job_memory` must be large enough for both. When it is full, the job gets "no
space left on device". The checkout and everything else outside of Docker stay on the disk.

### Sharing between repositories and profiles

A runner belongs to one scale set, so it takes jobs of one repository only. Slots belong to everybody who uses the profile. VMs
belong to a profile, and `max_vms` to the whole fleet. From that follow three cases that need a rule:

- **A runner that nobody needs any more**, for example because its job was cancelled, keeps its slot. If a job of another repository
  needs that slot, the controller takes the runner back. GitHub refuses if it has just got a job, and then it stays.
- **At `max_vms`, a job needs a VM of a profile that has none free.** Then a VM of another profile makes room: the one with the fewest
  jobs gets no new runner and goes when it is empty. That is allowed only
  - if no jobs wait for that other profile, or only such with a lower priority, or
  - if the other profile has at least two VMs more, or
  - if the job's own profile has no VM at all and it has waited for 30 minutes.

  So with the same priority two profiles divide the VMs evenly and then leave each other alone. Only with fewer VMs than profiles do they
  take turns, and the 30 minutes keep that rare, because every change costs a start.
- **A repository or a profile that is not in the configuration any more.** Its runners finish their jobs. A VM of an unknown profile gets no
  new runner and goes when it is empty.

A repository with a low priority can wait for as long as others have enough jobs. That is what the priority says; whoever does not want
it leaves the priority out.

### Where to create a VM

A profile lists candidates in order: machine type, zone, Spot or ordinary. If the cloud has no capacity, the next one is
tried and the failed one is left alone for some minutes. The same happens after a VM that never reported or broke, so that a bad
image does not create one VM after the other.

**Tiers.** A position in this order can hold several candidates that are worth about the same, for example similar machines in several zones or
clouds. For each new VM one of them is drawn at random, all with the same chance, so the VMs spread, and the cloud rarely takes all of them back
at once.

- Those that are left alone now are not drawn. The next tier comes only when none of a tier can be tried, and the earlier one is used again as soon as one of
  its candidates may be tried again.
- Each VM is drawn alone, also when several are created at the same moment. The draw does not look at the VMs that exist, so they are spread evenly only
  on average.
- When a job was lost too often and needs an ordinary VM (below), the first tier that has an ordinary candidate counts, and only those are drawn.
- Without `choose_by` (below) the order says what is cheap, and the controller does not ask for any prices.
- The policy stays a pure function: the seed of the draw is one more input. The log says for each new VM from how many it was drawn, and in which tier.

**By cost, if wanted.** Spot prices change, and an order made by hand grows old. With `choose_by` in a variant ([manual](cost.md)) the present price and the speed that somebody
measured make the order. The cost of a job is the price of the VM for an hour x `job_time` / slots. `cost` takes the lowest one, `time` the shortest `job_time` and then the
lowest cost.

- **The tiers are made anew for each decision.** All that are worse than the best by at most `similar` form one, and one of them is drawn as ever. A candidate that is left alone does not
  count, so after "no capacity" the next best is tried.
- **The fleet never stops because it knows no price.** The last price that was read counts, however old it is, then the one in the configuration. Candidates without any come after the
  others in the order and tiers of the configuration.
- **`max_price` does stop it.** It is a limit that somebody wrote to bound the cost, so nothing dearer is created, and the page says that this is why jobs wait. A Spot VM of unknown
  price is still used; for an ordinary one the configuration must have a price then.
- The cost assumes a full VM. Counting only the jobs that wait now would favour small VMs at the beginning of every burst, because GitHub assigns its jobs bit by bit.
- A job lost with a Spot VM costs time that the comparison does not contain. Google also tells how often Spot VMs are taken back; nothing uses that yet.
- Prices are read once an hour, by a provider that is a `cloud.Pricer`, beside everything else and already while the controller waits for the one before it. In the policy a price is
  one more input. The page shows how old each price is. The permissions for them are optional.
- The prices of the last 30 days are only for the page. A provider that can tell them is a `cloud.Historian`, and is asked once after the start, apart from the prices of now, so that a failure
  there changes no choice. For the others the controller remembers what it reads, and the database keeps it for the next one.
- **The page shows the order that counts now:** the places are calculated once more, by the same function, from those that can be used now. The others are below them, with the reason. A pause after a failure is
  only in memory, so a new controller tries all again.

### Variants: switching a profile to other VMs

A profile can have several **variants**, for example a cheap one and a fast one, and exactly one of
them is active. The status page switches between them (section 8). Workflows do not notice: the label in `runs-on` is the
profile, whatever variant is active.

- A variant has its own `vms`, `slots` and `job_memory` (which a candidate can replace for its VMs), and any later setting that depends on the machine. Everything else belongs
  to the profile, and `limits` count the VMs of all variants together. A switch can never raise a limit.
- **The configuration defines the variants, the status page only chooses one.** The choice is kept outside of the configuration
  (section 5), so that a deployment does not undo it. The controller only reads the configuration. A wrong definition costs money
  or stops jobs, and in a file every change can be reviewed and taken back.
- **Every profile has its own switch**, not one for all: a profile for releases often needs no variants at all.
- A choice can have an end ("fast, for 4 hours"). Then the default variant is active again. The end is stored as a point in time, so
  a restart does not prolong it.
- **A switch counts for new VMs.** A VM of another variant is drained like one that is too old: it gets no new runner, its jobs
  finish, then it goes. Until then it counts for the limits, so at `max_vms` the first VM of the new variant has to wait for it.
- Whether a VM is drained for this reason is decided anew each time and not remembered. After switching back, the VMs that are still
  there are used again.
- Every VM has its variant as a label, and its orders keep the `slots` and the `job_memory` that it was created with. So a restart in the middle of
  a switch changes nothing. A VM whose variant is not in the configuration any more is drained.

The policy stays a pure function: the choice is one more input, and with the time, which it already gets, it knows the active variant.

### Lost Spot VMs

1. The cloud takes the VM back with short notice (Google: up to 30 seconds). The agent waits for that notice, reports it, and
   **stops every runner politely, with SIGINT**. The runner then ends its job and tells GitHub, which knew it after 5 seconds in our
   test. The agent starts its runners so that they do not ignore the signal.
2. Without a notice, or without time for it, the controller sees that the VM is gone, but **GitHub notices the loss only after
   almost 10 minutes**. Until then the job counts as running, and GitHub refuses to remove its runner. Nothing we tried is faster.
3. In both cases GitHub shows an ordinary failure. The controller calls it a loss if the VM of the runner is gone or has reported the
   notice, or if that happens within about 35 seconds after the failure. GitHub's news can be faster than the report, so an idle
   VM on which a job has failed is not deleted before a report that is younger than the failure.
   A job that failed on a VM that stayed is a real failure and is **never** repeated.
   While the cloud does not say which VMs exist, a VM where a job has just failed is not deleted: it may have been taken back meanwhile.
4. The controller waits for the workflow run to finish, because GitHub refuses to repeat a job of a run that is still going. It asks
   once a minute, and sooner when a job of the run ends. A run that a person cancelled is left alone. The jobs of a run have the names
   of their runners, so the controller finds the lost ones and asks for **these jobs** to be run again.
5. **Next to a real failure, several lost jobs of one run are repeated one after the other.** The first repetition starts a new
   attempt of the run, and in it every job has a new id. The controller waits for the end of that attempt and repeats the next one.
   GitHub's "repeat all failed jobs" does it in one step, but repeats real failures too, so it is used only when every failed job
   of the run was lost.
6. After two losses of the same job, the next VM of the profile is an ordinary one, if the profile has any. After `max_retries` the
   controller gives up and says so. The earlier attempts of the run tell how often a job was lost, so a restart does not forget it.
   GitHub allows 50 attempts of a run.
7. After 24 hours the controller stops waiting for the end of a run.

After a start the controller asks the cloud which VMs it took back in the last 24 hours (at Google the operations
`compute.instances.preempted`, the only trace of such a VM), and GitHub for the jobs that they had. So a loss while no controller ran
is repeated too, and one that an earlier controller had not come to. It asks once more when GitHub calls a job failed whose VM the
controller does not know: after a restart a VM can be taken back before the controller has taken it over. All this needs the
permission `compute.zoneOperations.list`. Without it, such a loss stays a failure, and the log says so.

Repeating a job also repeats the jobs that depend on it. That is right for tests and wrong for a job that publishes
something halfway. Such jobs belong in a profile without Spot.

### VM hours after a restart

The VM hours of the last 24 hours must survive a restart, or a day with restarts could pass the limit. A Prometheus would know them,
but the limit must not depend on a service that is optional. So the cloud says it: after its first list of the VMs, the controller
reads which VMs were created and deleted before (at Google the operations `insert`, `delete`, `compute.instances.preempted` and
`compute.instances.deferredDelete`, with the permission `compute.zoneOperations.list`). It knows its own VMs by their names, and it does
not matter which version created them, or how often it was restarted.

If a part is not known, the limit rather stops too much than too little, but never for good:

- **While the past cannot be read, no VM is created for the first 10 minutes.** VMs that exist go on and take jobs. The controller
  keeps trying, at least every 15 minutes, for a day.
- **After that, the unknown time counts as if the limit had been used up evenly in it.** At a limit of 48 that is 2 hours for each unknown
  hour. It passes out of the last 24 hours bit by bit, so new VMs are possible again, at about the pace that the limit allows on
  average. Once the past can be read, the real number takes its place.
- **Google promises to keep finished operations for one hour only**, and usually keeps them for up to 14 days. The oldest operation in the
  list shows how far back it goes. What is before that counts as unknown too, except the time before the first scale set of the fleet was
  created, when there were no VMs. So a fleet that did nothing for weeks may start its first day with an incomplete count.
- A VM that is gone without a known end counts until now, or for its maximum run time if that is shorter.
- The status page, the metrics and the log say when the count is incomplete, why, and how many hours are assumed.

What stays: without the permission, a controller that is restarted again and again after more than 10 minutes can still pass the limit,
because each one only guesses. A zone that was removed from the configuration is not asked.

The cloud's operations do not name the variant. So VMs that were deleted before the start are in the total, and the page says how many hours
are in no variant. If a Prometheus is configured, the controller reads back how many VMs of each variant there were, and divides these hours like
that. This is for the page, `/metrics` and `/mcp` only: the limit counts the total, which comes from the cloud alone.

### Never forget a VM

- Every VM carries the fleet's label. The cloud's list is the truth: the controller needs no database, and rebuilds its
  state from the cloud and from GitHub after a restart. The only things it stores are the chosen variant and changed settings (section 5),
  which are wishes of a person and can be read nowhere else. The orders in the VM's metadata name its runners.
- A VM whose creation failed for any reason but missing capacity may exist all the same. The controller deletes it, and counts it
  until it is missing in the cloud's list. The controller asks for that list every 30 seconds, and every 10 after an order to delete.
- A list that lacks one of the fleet's zones, because the cloud does not reach it, counts as no list at all.
- Every VM is created with a maximum run time after which **the cloud itself** deletes it, whatever happened to us: `max_age` and
  6 hours, which is how long a job may take by GitHub's default. Verda cannot do that, so there a second program does it (section 6b).
- An agent without a job and without a sign of the controller for 30 minutes shuts its VM down. The cloud keeps a VM that shut itself
  down, with its disk, until the next controller deletes it.

## 4a. Sending jobs elsewhere: the route job

Other providers and GitHub itself give free minutes each month. With `route` ([manual](route.md)) the controller tells a workflow where each of its jobs should run. It is off by default.

**Why a job that asks.** GitHub never changes `runs-on` of a job that is queued, and a runner of ours cannot hand a job over. A variable of the repository would be the same for all jobs until it changes, so
many jobs at once would go over a limit. The label of a job may come from the output of an earlier job, though. So the workflow begins with a route job.

**The controller answers it without a machine** (`internal/github/answer.go`). It registers a just-in-time runner and speaks the protocol of GitHub's runner itself: open a session, wait for
a job, take it, read the input `jobs`, and end it with the output `runs-on`. A real runner in its place would let every workflow run code beside the keys of the controller. This way nothing of a job is ever
run or even read, except for that input. The labels in the answer come from the configuration only.

- The protocol is not documented. It is that of [actions/runner](https://github.com/actions/runner), and [SuperCI](https://github.com/supercorp-ai/superci) uses it in the same way. If GitHub changes it,
  route jobs wait or fail, and the rest of the fleet goes on. Workflows that must run have the way out with `label` and `reserve`.
- It is an ordinary runner of the repository and not a scale set, because that is what was tried. Two of them wait in each repository, so a question is answered at once; when one gets a question,
  another takes its place. There is no polling, so it costs GitHub's REST API almost nothing. The runners go when the controller ends. After a crash GitHub removes them within a day.
- GitHub gives no job to runners of an old version, so the version is the one that GitHub offers for the repository at that time.
- Only a controller whose fleet is active begins to answer. Two of them during an update do no harm: each question gets one answer.

**The choice is a pure function** (`internal/route/choose.go`): kinds, limits, use and questions in, labels out. Each job takes the first place of its kind with room, and counts at once for the next job.
Several places can have the same position in the order. Of these the one with room is taken that has used the smallest part of its limit, of its minutes, or of its jobs if it has no limit of minutes. So all free minutes are used up
at about the same time, without a draw and without memory. That needs a limit for each of them. The configuration has a list inside the list for it, as for tiers of VMs, so an order without one means what it always meant.
**A place that may be paid.** `paid: true` belongs to a place of a kind, not to the limit and not to the question: one kind may go on at a provider that the others must leave, the provider stays one place with one count of
minutes, and no workflow can decide to spend money. It is allowed only in the last position, so all free minutes go first whatever the order. Too many jobs at once at a place with minutes left does not lead to paying: the
job waits there, because cost comes before waiting. If the use is not known the job goes to the place that may be paid, because another one might refuse it.

The page and the MCP server show the place that the same function would choose now, and why the others get nothing.

**A kind can be for some repositories only.** Each repository then needs only the profiles of the kinds that it may use, so a profile for releases stays closed for the others. The list decides about the answer alone. What keeps
a workflow from naming the label itself is the list of profiles of its repository, and for other providers nothing here.

**What a place has** is counted by the controller, because GitHub's own number for a personal account cannot be read by an App, and others have none that is the same everywhere:

- The jobs that run or have ended come from the reader of the jobs elsewhere (section 8), up to a minute late. For the month, the history has those that ended 12 hours ago or earlier, and the reader the later
  ones. On the first day of a month the history is not needed.
- A job that was sent counts at once. It stays booked for its workflow run until it is seen there, or until the run has ended, because a job may be skipped. Nobody knows how long a job will take, so
  it counts 10 minutes at least until it has ended.
- A place may count a minute on some machines more than once. `counts_as` at the place says so by label, for everything above: the history keeps minutes of the clock with the label, and they are multiplied when they
  are read. So a change of the setting holds for the whole month.
- Bookings are only in memory. After a restart the jobs that already wait or run are seen again; those that still wait for other jobs of their workflow are not, until they are queued.
- Each answer is remembered for 30 hours, and in the history if there is one, only to show the kind of each job in the list. A job has no mark of the answer it came from, and its name need not be the one in the
  question, so the page looks for the same name first, then derives the kind from the place and the label, and says when several are possible. No decision depends on it.
- What is not known is no room: without fresh numbers a place with a limit gets nothing. The last place of each kind has no limit, so every job has somewhere to go.

*Seen in a trial with real GitHub, December 2026:* the answer came 1.3 to 1.4 seconds after the job was noticed, GitHub listed no billable minutes for it, jobs ran at GitHub and at another provider as told,
and repeating the failed jobs kept the labels. The first question of a real workflow was answered within two seconds, also December 2026. *To verify:* runners that wait for hours, many questions at once, and what each provider does when its minutes are used up.

## 5. Configuration

One YAML file, read at the start and checked completely before anything is done. Secrets are never in it, only the paths of
their files. [`config.example.yaml`](../config.example.yaml) shows what the current version understands, without variants, which
have [a page of their own](variants.md). What it does not understand, it refuses. This is the goal:

```yaml
fleet: example
github:
  app_id: 123456
  private_key_file: /run/secrets/github-app.pem
provider:
  google:
    project: my-ci-project
    subnet: ci                 # must exist in the region of every VM below
    image: projects/my-ci-project/global/images/family/runner-fleet
  aws:                         # optional, beside Google or alone: section 6a
    bucket: my-ci-mailbox
    bucket_region: eu-central-1
    subnet: ci
    security_group: ci
    image: runner-fleet
    instance_profile: runner-fleet-vm
    schedule_role: arn:aws:iam::123456789012:role/runner-fleet-end
  verda:                       # optional too: section 6b
    client_id_file: /run/secrets/verda-client-id
    client_secret_file: /run/secrets/verda-client-secret
    bucket: example-fleet-verda
    bucket_endpoint: https://objects.example.com
    bucket_region: eu-north-3
    access_key_file: /run/secrets/bucket-access-key
    secret_key_file: /run/secrets/bucket-secret-key
limits:                        # both are required
  max_vms: 8
  soft_max_vms: 2              # optional, for each variant by itself; from here on a new VM is only for a job that has waited for soft_max_wait
  soft_max_wait: 15m
  max_vm_hours_per_day: 100    # in the last 24 hours; above it: no new VM, and a metric to alert on
profiles:
  fleet:                       # with variants: slots, job_memory and vms are in each of them
    idle_timeout: 5m
    max_age: 12h
    wait_for_slot: 10m         # or forever; default 0s: a job without a slot gets a new VM at once
    max_retries: 3
    default_variant: cheap     # required with variants
    variants:
      cheap:                   # optional: choose_by, max_price and similar, with job_time and price for each of the vms
        slots: 2
        job_memory: 6g
        vms:                   # tried in this order; one of an inner list is drawn for each VM
          - - { type: e2-standard-4, zone: europe-west1-b, spot: true }
            - { type: e2-standard-4, zone: europe-west1-c, spot: true }
          - { type: e2-standard-4, zone: europe-west1-b, spot: false }
      fast:
        slots: 2
        job_memory: 6g
        soft_max_vms: 4          # instead of the one below limits; soft_max_wait works in the same way
        vms:
          - { type: n4d-standard-4, zone: europe-west1-b, spot: true, disk_type: hyperdisk-balanced }
          - { type: n4d-standard-4, zone: europe-west1-b, spot: false, disk_type: hyperdisk-balanced }
          - { type: n4d-standard-8, zone: europe-west1-b, spot: false, disk_type: hyperdisk-balanced, slots: 4 }    # also job_memory, docker_memory
  fleet-release:               # without variants
    slots: 1
    reuse: false               # default true; false: each job gets a new VM, which goes after it
    job_memory: 12g
    docker_memory: 6g          # part of job_memory; without it Docker's data is on the disk
    idle_timeout: 2m
    vms:
      - { type: n4d-standard-4, zone: europe-west1-b, spot: false, disk_type: hyperdisk-balanced }
choices:                       # where the chosen variants are kept; without it nothing can be switched
  kubernetes: { config_map: runner-fleet-choices }
repositories:
  - { name: example/app, profiles: [fleet, fleet-release], priority: 10 }
  - { name: example/api, profiles: [fleet] }    # route: true lets its workflows ask where to run: section 4a
status:                        # without it the controller listens nowhere
  listen: ":8080"
  password_file: /run/secrets/switch-password    # for the login that is needed to switch a variant on the page
  login_to_read: true          # looking at the pages needs it too
```

Not every machine type accepts every type of disk, so a candidate can name one; `pd-balanced` is the default.

Profiles do not share VMs in the first version. That is simple and safe, and costs a little packing.

### Where the chosen variant is kept

The controller can move to another machine at any time, so a file beside it is not enough in a
cluster. The first store is therefore a Kubernetes **ConfigMap**. The rest of the program does not know that. It sees only this:

```go
// Store keeps what a person chose. It decides nothing.
type Store interface {
    Load(ctx context.Context) (Choices, error)   // no error if nothing was ever saved
    Save(ctx context.Context, c Choices) error   // ErrConflict: somebody else changed it since Load
}

type Choices struct {
    Profiles map[string]Choice // a profile that is missing uses its default variant
    Settings map[string]string // a setting that is missing is as in the configuration
    Revision string            // of the store, for ErrConflict; without meaning for everybody else
}

type Choice struct {
    Variant string
    Until   time.Time // zero: until somebody changes it
}
```

- **Another place is one more implementation and one more key below `choices`**, exactly one of which may be set. Checking names,
  the end of a choice and the default are outside of the store, so no implementation repeats them. All implementations pass the
  same tests, the ConfigMap against a pretended Kubernetes.
- The second one is a file (`choices: { file: { path: ... } }`), for those who run the controller without Kubernetes.
- **Save first, then switch.** If saving fails, the status page says so and nothing changes. It never shows a choice that a restart
  would forget. After `ErrConflict` the controller loads the choices again and the person sees the new state.
- **If the store does not answer**, the last known choice stays. After a start there is none yet: then the default variant is
  used, no VM is drained because of its variant, and the controller keeps asking. Jobs do not wait for the store.
- A choice of a variant that the configuration does not have counts as no choice. The log and the status page say so.

A choice is one line of text, `fast` or `fast until 2026-12-01T18:00:00Z`, so a person can write it too. Choosing the default removes the
line. The controller reads the store every minute.

The ConfigMap is in the controller's own namespace and has one key per profile and changed setting. It holds nothing secret. The controller needs `get`
and `update` for this one name. Kubernetes cannot limit `create` to a name, so there are two ways: allow `create` for ConfigMaps in the
namespace, or create an empty one beforehand, which needs less permission. Whoever deploys it with a tool that restores what it
deployed must exclude its `data`, or the tool undoes every switch.

### Settings that change while the fleet runs

The settings that weigh cost against waiting can be changed on the status page: `soft_max_vms` and `soft_max_wait` for all variants and of
each one, `idle_timeout` and `wait_for_slot` of each profile ([manual](settings.md)). They are kept in the same store, below `setting.` and
their place in the configuration, such as `setting.profiles.fleet.idle_timeout: 2m`. No profile can have such a name, so stores of older versions stay valid, and an older version
warns about these keys and leaves them alone.

- **The configuration stays the default.** Only what differs is stored, so everything else follows the configuration.
- **The hard limits cannot be changed there.** They bound the cost, whoever has the password.
- The policy stays a pure function: before each decision, the changes are put over its settings, also by a pure function. It checks them,
  and one that is wrong does not count.

### Earlier versions

**An update of the controller needs nothing else.** There is no release yet, so every commit on `main` counts as a version.

- **Configuration:** a new version accepts every configuration that an earlier one accepted, unchanged. A new field is optional, and
  without it everything is as before. No field is removed, renamed or given another meaning, and no default changes. If something has to be written in another
  way, the old way stays too.
- **Tables of the history:** the controller that leads brings them to what it needs, in numbered steps (`internal/history/migrations`). The database knows which ones it has. Each step is
  done completely or not at all, one controller at a time. During an update the old and the new controller use the same tables, and somebody may go back to an older image, so:
  - a step only adds: tables, indexes, and columns that may be empty or have a default. It never renames, removes or narrows anything;
  - a step that was merged never changes. A correction is a new step;
  - a controller goes on with a database that has more steps than it knows;
  - a step that fails or takes long stops only the history, and is tried again. Jobs and VMs do not notice.

  `TestEarlierTables` goes from the tables of every earlier version, with data in them, to the newest ones. A new step needs a file with such data.
- **Store of the choices:** the same. What an earlier version saved stays valid, and new keys do not disturb the old ones.
- **VMs that exist:** a new controller takes over the VMs of the one before it, with their labels, orders and reports.
- **Agent in an older VM image:** it works with a new controller, and a new image works with an older controller. Orders and reports only get new optional fields, and
  each side ignores what it does not know. A feature that needs the agent has no effect until the image is built again; its manual says so,
  and it is off by default.
- **Permissions:** a new version runs with those of the one before. Without a new permission only the new feature is missing, and the log
  says which permission it needs. The pull request and [the setup](setup.md) name it.
- **The way back is not promised.** An older version refuses a configuration with fields that it does not know, instead of ignoring a limit that somebody
  relies on. So go back with the configuration of that time. In the store it warns about keys that it does not know and leaves them alone.

An exception, for example for security, needs a decision by the owner before it is built, and its pull request begins with what to do at the update.

Tests keep this true: `internal/config/testdata/earlier` has configurations of earlier versions and what they mean. A pull request
that adds a field adds it to `all-fields.yaml` there, and changes nothing else in these files.

Before this was a rule, two changes broke it: repeating lost jobs came switched on (`max_retries: 3`), and `disk_gb` below 20 is
refused since the image needs that much.

Since then, by decision of the owner: `soft_max_vms` counts for each variant by itself, and no longer for all profiles together. With one profile without variants
nothing changes. With several profiles, more VMs may start without a wait, up to the hard limits. To have about the same number as before, set a lower one.

## 6. Controller and VM without a connection

Neither side opens a port to the other. They leave messages in a place that the cloud provides. At Google that is the VM's
metadata:

- **Orders:** the controller writes the wanted slots, with their one-job configurations, into the VM's metadata. The agent
  waits for changes at the metadata server.
- **Reports:** the agent writes its state (ready, slot free, slot broken, being taken back) into the guest attributes, which
  the controller reads through the API. Google allows only about 10 of these calls per minute and VM, so the agent writes on
  changes, joined together, and not as a heartbeat.

What the trial showed, and what follows from it:

- Both directions are fast: an order arrives in 1 to 2.5 seconds, a report can be read within about half a second. The limit
  of calls is the real delay: with steady reading a report waits up to 6 seconds. The controller reads as often as allowed after
  an order and until a new runner has its job, and rarely from a VM where nothing is expected.
- Google needs 3 to 6 seconds to finish a change of the metadata. Changes for one VM are therefore joined together.
- A change replaces **all** metadata of the VM and needs the fingerprint of the last one. The controller always writes the
  complete orders, with a number that is never used twice, because a call that broke off may still have arrived.
- One value can have 256 KB in each direction, exactly as documented. That is far more than the configurations of one VM need.

**What the agent does with it:**

- It starts every runner that is new in the orders, once, and removes every runner that is not in them any more. A container stays
  until then, also when its job is done. So an agent that restarts finds everything it needs in Docker.
- It learns from the output of the runner (`Running job:`) that a job has started.
- **It measures what each job uses** ([manual](watching.md#what-a-job-used)), for people only. Each job has a container, so the kernel counts for it, but the counters vanish with the container, and
  of the memory of the processes the kernel keeps no highest value. So the agent reads them every 2 seconds from files in memory, which costs next to nothing. Whatever fails there means only that the use is not
  known. The report has the use of the last 50 jobs, also when their runners are gone from the orders, because the controller may read it late. Before it deletes a VM, the controller looks once
  more if the use of its last job is still missing, at most 10 seconds after the end of the job, and only if the agent measures at all.
  - The page cache is apart, because the kernel fills all free memory with it. What a job needs is its processes and the files in memory, at the same moment.
  - The most that a job had on the disk is not measured. It would mean to go through all its files, and the disk of the VM as a whole does not tell which job it was. What the job wrote is known, and is at least about as much.
- Three runners in a row that end without a job make the VM *broken*: it gets no new runner, and goes when its jobs are done.
- For its 30 minutes without a sign (section 4) every change of the orders counts as a sign. The controller sends the same orders
  again when there was nothing to say for 10 minutes.

This belongs to the provider, so the core sees only this:

```go
type Provider interface {
    Create(ctx context.Context, spec Spec) error           // ErrNoCapacity: try the next candidate
    Delete(ctx context.Context, vm Ref) error
    List(ctx context.Context) ([]VM, error)                // everything with the fleet's label, with its last orders
    Send(ctx context.Context, vm Ref, orders Orders) error
    Report(ctx context.Context, vm Ref) (*Report, error)
}
```

A cloud without such a mailbox can use an object store, as AWS and Verda do (sections 6a and 6b). Each cloud also has a name and an icon for the status
page, which marks everything with its cloud.

## 6a. AWS, and two clouds at once

*Built in December 2026* ([manual](aws.md)). Nothing of it has run at the real AWS yet; what only a trial can show is listed at the end. AWS EC2 does the same
as Google, but several things that Google gives have to be put together from other services:

| Need | Google | AWS |
|---|---|---|
| Mailbox | Metadata and guest attributes of the VM | Two objects for each VM in a private **S3** bucket |
| The VM may use only its own mailbox | By itself | A role for the VMs that reaches nothing but `${aws:userid}` in the bucket, which contains the id of the VM |
| The cloud deletes the VM after its maximum run time | `maxRunDuration` | A one-time schedule of **EventBridge Scheduler** that terminates it, and a `shutdown` that the VM plans at its first start |
| VMs that are gone, for the VM hours and for lost jobs | Finished operations | Empty objects in the same bucket, one when a VM is seen first, one when it has ended and one when AWS takes it back |
| Notice before a Spot VM is taken back | 30 seconds | 2 minutes; the agent asks for it every 5 seconds |
| Keys of the controller | A key or an exchanged identity | Short-lived ones only: a web identity (OIDC) from Kubernetes, or whatever else AWS's own library finds |

**Mailbox.** The agent asks S3 every 2 seconds whether its orders have changed, and writes its report into the other object. S3 shows every
change at once to everybody. The price of these questions is far below a cent per VM and hour. A queue (SQS) would be a little faster, but the last
orders are also the memory of the controller, and a queue keeps no last value. Links that are signed beforehand would need no role for the VM, but
they end with the short-lived key of the controller that made them, so a longer pause of the controller would cut off its VMs.

**The VM therefore has a role**, unlike at Google. It may read its orders and write its report, and nothing else. Jobs do not reach the metadata
service, where its keys are: the firewall is the same as at Google, the service answers only the second version of its protocol, and its answers
end at the VM (hop limit 1). Whoever got the keys all the same could read the one-job configurations of the VM that they are on already.

**The life of a VM.**

- `RunInstances` gets the name of the VM as its token, so a repeated call does not create a second one. A creation is done when the VM runs *and* its
  schedule exists; without the schedule the VM is deleted at once.
- A VM that shuts itself down is terminated, not kept.
- EC2 shows a new VM in its lists with a delay. The provider remembers what it has created, and a list in which such a VM is missing in its first
  two minutes counts as no list.
- No capacity, no Spot capacity, a used up quota (it counts vCPUs, separately for Spot) and a type that the zone does not have all mean: try the next candidate.
- EC2 lists a terminated VM for about an hour, with the reason and the time. The controller keeps both in the bucket. A VM that ended while no controller ran for longer
  than that has no known end and counts for its maximum run time at most; a job lost with it is not repeated.
- The controller deletes the orders of a VM that is gone. Everything else is deleted by a lifecycle rule of the bucket after 14 days.

**Two clouds at once.** `provider` may name both, and every candidate belongs to the cloud whose zones look like its own: `europe-west1-b` is
Google, `eu-central-1a` is AWS, `FIN-03` or `us-southwest-1` (without a letter at the end) is Verda. So one profile can fall back from one cloud to the
other, draw from both (tiers, section 4), or have a variant in each. The limits count the VMs of all clouds
together.

- The controller asks each cloud for its list separately. If one does not answer, its VMs still count, and the other one goes on. Creating a VM there fails
  like any other candidate, and the next one is tried. If the cloud was not even asked, because there is no valid key, nothing can be left of the VM, so it does
  not count.
- **A cloud that has not answered since the start may have VMs that nobody knows,** and `max_vms` must hold all the same. Its own limit,
  `provider.<cloud>.max_vms`, says how many they can be. As many count as if they existed, and the others share the rest. So the start waits only
  until the cloud has failed once, or for 30 seconds. Without this limit everything waits, because the cloud could have all of `max_vms`.
- Until then the VM hours of that cloud are assumed: its part of the daily limit, as large as its part of `max_vms`, used up evenly ([as after a restart](#vm-hours-after-a-restart)).
- The jobs on unknown VMs are among those that GitHub counts. It also says how many jobs run, so those that run on no VM that is known get no other one.
- When the cloud answers, its VMs are taken over, its past is read, and its lost jobs are repeated. Each cloud does all that by itself.
- A cloud at its own limit is left out like one without capacity. If a profile has no other cloud, it can take the place of another profile there, by the same rules as at
  `max_vms`.
- **Missing credentials** end the program only if there is a single cloud. With two they are looked for again whenever they are needed.

**Which image, network and firewall** is found by name, so that the same names work in every region: the newest own AMI with the tag
`runner-fleet-image`, the subnet with the `Name` in the zone, and the security group with the name in its network. A region that is not in the
configuration any more is not asked. Its VMs end by their schedule.

**Notice of two minutes.** A job that ends in the first 90 seconds is not lost, so the agent stops its runners politely only 30 seconds before the
end. New jobs do not come from the notice on.

**Local disks.** Some types of both clouds have an NVMe disk inside. The VM uses it by itself for the data of the jobs' Docker, which is what `docker_memory`
does with memory. It is empty at the start and gone with the VM. The workspace of a job stays on the disk of the VM, beside the image of the job. Only the
first local disk is used, and without one, or if it does not work, everything is on the disk of the VM.

**amd64 only**, as before. The image and the job image would have to be built twice for arm64; nothing in the controller stands in the way.

**Libraries.** The provider uses AWS's own library for Go. Signing, finding short-lived keys and repeating calls are easy to get wrong, and we cannot try
them in CI.

What a first try with real VMs showed is in [section 10](#the-first-try-at-aws).

## 6b. Verda

*Built in December 2026* ([manual](verda.md)). Nothing of it has run at the real Verda yet. Verda rents VMs, has Spot prices and little else, so more is missing than at AWS:

| Need | Verda has | What we do |
|---|---|---|
| Mailbox | Nothing | Two objects for each VM in a bucket that speaks S3, there or elsewhere |
| The VM may use only its own mailbox | No identity for a VM, and keys that reach every bucket | Links that are signed beforehand: one to read the orders, one to write the report |
| The cloud deletes the VM after its maximum run time | Nothing. A VM that is off costs as much as one that runs | The **guard**, a second program |
| VMs that are gone | They vanish from the list. An evicted one looks like a deleted one | Empty objects in the bucket, as for AWS, and one more before each deletion of our own |
| Notice before a Spot VM is taken back | None | The job is repeated afterwards |
| VM image | Only by copying the disk of a VM, which costs money as long as it exists | A plain Ubuntu that installs a bundle at its first start |
| Keys of the controller | One kind, which may do everything | Two files, never on a VM |

**What ends a VM if the controller does not?** We looked for a way without a key on the VMs, because every key can create and delete VMs, and jobs are strangers. There is none inside of Verda: no
end time, no action after a shutdown, no key with fewer rights, no limit for the costs but the prepaid balance. So the end comes from outside. `runner-fleet guard` looks once at the list, and
deletes VMs of the fleet that are past the end in their tag, those that are off, and disks that belong to nothing. It needs neither the controller nor GitHub, and deletes VMs also while
the bucket does not work. It has to run where it does not fail together with the controller.

- **A guard that has died is noticed.** Each time that it has done all its work it leaves its time in the bucket. If that is older than an hour, the controller creates no VM at Verda, and the next candidate is tried.
- The VM plans its own `shutdown`, and the agent shuts it down after 30 minutes alone. Neither ends the costs, but the guard deletes such a VM at its next look.
- The controller does the same clean-up every 5 minutes.
- **The risk that stays:** if both are down for long, the VMs run until the balance is used up. The manual says so first, and asks for a small balance without automatic top-up.
- What is younger than 15 minutes is left alone, because a creation may be under way.
- With less than `min_balance` no VM is created, because at zero Verda ends those that run.

**Links.** A link holds for one object and for reading or writing, and until an hour after the end of the VM, at most a week. The key that signs them is a fixed one, so they do not end sooner, as they would
at AWS. They are in the start script and in a file that only root can read. A job is nobody on the VM (section 7) and sees neither, and the firewall closes all addresses where a cloud could have
a metadata service. Whoever got them all the same could read the one-job configurations of that VM, and write a false report about it. They could not reach another VM, a key or the bundle.

**The start of a VM.** The start script is short: it holds the links, fetches the small part of the bundle and starts what is in it. The packages are installed while the image of the jobs is
downloaded. CI installs the same bundle on an Ubuntu without Docker, and runs the tests of the VM image on it. The VM closes its own firewall and its SSH, because Verda has no firewall in front of it.
The layers of the image are packed with zstd and not with gzip, Docker's default: the file is a sixth smaller and was loaded in 6 seconds instead of 14 on the same machine.
Verda creates no VM without an SSH key. So the controller adds one named `runner-fleet-` and the fleet, if there is none with that name, and throws its private half away. All controllers of the fleet use it; two that start at once may add
two, which does no harm. The VM deletes it at its first start.
Because this takes longer than a VM from an image, a provider can say how long its VMs may take until the first report (`cloud.Slow`): 10 minutes here instead of 5.

**Creating.** The controller first asks for the guard's sign, the balance and the stock, and for the bundle. The order itself is never repeated: if its answer is lost, the VM is found by its name and deleted. "No capacity" and "too many orders" mean: try
the next candidate.

**VMs that are gone.** A VM that is missing in a list is asked for by its id before it counts as gone. If the answer to its order was lost there is no
id, so in the first two minutes a list without it is not believed: otherwise another VM could take its place, and it could show up after that. If nobody has noted that it was to be deleted, Verda has taken it back, at the time when it was seen last. While
the controller runs that is seconds ago. If none ran, it is the time of its last sign, and a job that failed by itself in between is repeated once without need.
The audit log of Verda (`GET /v1/audit/log`) knows the reason of each end, but only for keys of an owner or administrator, so nothing depends on it.

**What the first trial at the real Verda showed** (December 2026, one VM at a time):

- A VM was ready 61 seconds after its order. 19 of them were the installation: 10 for the packages and 8 to load the image of the jobs. Four jobs at once worked.
- Tags come back as they were sent, and the object storage takes the links.
- A VM that was deleted behind the controller's back was noticed, and its job was repeated as soon as GitHub had given it up, more than 9 minutes later.
- An idle VM was deleted together with its disk, and nothing was left in the trash.
- With the controller stopped, the guard deleted a VM that was off, at its first look after the 15 minutes. Its disk was gone too.
- New API credentials worked without a restart.
- A metadata service answered neither a job nor a container, and a job that is root in its container found neither the start script nor the log of the installation.
- An order needs an SSH key (above).
- **A download from the object storage can hang.** One did for about 100 seconds until the server closed it, and the next try was fast. So the VM gives a download up that stays below 5 MB/s for 5 seconds, and
  goes on where it was. Each further try may be slower, so a slow network is not cut off again and again.

**Not seen yet:** whether the object storage tells when nothing has changed (the agent works without that, too), the guard deleting a VM that is past its end, several VMs at once, and a Spot VM that Verda itself takes back.

## 7. Security

**Who is trusted:** the people who can push to the configured private repositories, and, less, the packages their jobs install.

- **The controller holds the only valuable keys.** Creating runners in a repository of a personal account needs the permission
  *Administration: write*, which can also change or delete that repository. Repeating jobs needs *Actions: write*. The GitHub App
  is therefore installed only on the repositories of the fleet, and the controller runs away from the job VMs.
- **VMs have no cloud identity** (no service account) and accept no inbound connections. At AWS they have one that reaches only their own
  mailbox (section 6a), and at Verda two links with the same reach (section 6b).
- **Each job has its own container and its own Docker daemon** under [Sysbox](https://github.com/nestybox/sysbox): root in the
  job is an ordinary user on the VM. No privileged container, no Docker socket of the VM.
- **Jobs reach the internet only:** not the VM, not other jobs, not private networks, **not the metadata server**, where the
  one-job configurations of their neighbours are. The agent sets up this firewall before it starts the first runner. For IPv6 it
  drops everything: the network of the jobs has none, but root in a job can turn it on, and the VM would answer. CI proves all this
  with root in the job.
- **Jobs of a VM share one Ethernet.** Root in a job can claim the address of the job beside it and so disturb its connections. What
  goes over TLS stays secret.
- **What stays:** one kernel for all jobs of a VM, and VMs are reused by default. A kernel exploit in one job can reach the jobs beside it and
  after it. Whoever does not accept that sets `slots: 1` and `reuse: false`, which gives one fresh VM per job (section 4). Jobs with
  production keys should run in such a profile or elsewhere.
- **The status page can change two things: the active variant, and the settings in section 5.** The worst that somebody can do with them is
  to choose another variant from the configuration, to let VMs stay idle, or to let jobs wait, all within the same hard limits. It is off
  until access to it is configured (section 8).
- **The answers of section 4a** run nothing of a workflow. The job that asks has a token without permissions.
- **Public repositories are refused** at the start and checked again every hour. If one becomes public, its scale sets are paused, and the
  other repositories go on. A repository that is public from the start gets no scale set. If all are public, the controller ends.

## 8. Operation

- **Metrics** for Prometheus: waiting and running jobs per repository and profile, waiting time, VMs by state, VM hours, the
  active variant, slots used, jobs lost and repeated, errors by kind, time since GitHub and the cloud last answered
  ([list](watching.md)). They are written without Prometheus' library: they are few, and all come from one copy of the state.
- **Log:** one JSON line per decision, with its reason ("create: 3 jobs, 1 free slot").
- **Status page:** on the internal port: queue, what keeps jobs waiting, VMs, what runs where, links to the jobs, the last decisions,
  the active variant of each profile and until when, VMs that are still drained after a switch, the VM hours of each variant in the last 24 hours, and whether the VM hours are complete. Everybody who reaches
  the port may read it.
- **The page is for one look:** first one table of the repositories, with what waits and runs now and what ended in the last 24 hours, and the
  jobs of each hour. Below, jobs and VMs are side by side on a wide screen, each on a half (the jobs on three fifths below 1900 px), in blocks of the same fixed height that scroll within, so the page does not
  jump when VMs come and go. Nothing else may push the page either: a block is there also when it is empty, a reason or a warning has its place within a block
  or in the first line of the page, and `TestSteadyPage` compares the blocks in different states. Other charts, decisions and definitions follow. A VM that is
  broken or goes says why and since when.
- **Jobs that wait or run** are in the same list as those that ended. The messages do not name jobs for which there is no room, and tell a new
  controller nothing about the jobs that run already. So the controller asks the REST API, only while there is something it does not know, with
  a pause after each answer that grows with the number of calls. Decisions use only one thing of it: how long the jobs have waited (section 4). The VM says at once that a runner has a
  job, and GitHub says only later which. Until then no job may be in the list twice: the runner's job is the one that waits if only one does, and otherwise the oldest one is marked as
  probably starting.
- **What a job runs for** (`status.Trigger`): the event, the branch and the pull request. It takes no call of its own: a message about a job has the event and the reference of its workflow, such as
  `refs/pull/12/merge`, and the REST API tells the event and the branch with each workflow run. That API lists the pull requests that are open **now** for the branch of a run. So the number is missing
  after the end of the pull request, and an old run on a branch that is used again would get a wrong one: only a pull request whose last commit is that of the run counts. The controller keeps the number
  that it has heard once, and the database keeps it for the next one.
- **Jobs that ended in the last 24 hours:** results, losses and repeats for each repository, average waiting and running time, and a list with
  links. A new controller asks GitHub for them, because GitHub is the only one who knows the jobs that ended while none ran. It recognises
  its own by the names of their runners, which no other job ever had, so none counts twice. That takes a call for each workflow run, so with a database the controller first
  reads there what ended (`history.Recall`), and GitHub adds the rest. Names of jobs do not go into metrics: each
  would be a new series. The only exception needs a database and has a limit: the run time of the jobs that run often (below).
- **Charts of the last 24 hours** on the page: VMs, running and waiting jobs, the longest wait, VM hours, or of the last 6 hours or the last hour. The history is in memory. The time
  before the start is calculated from the jobs and VMs in the database, or read back from a Prometheus that collects the metrics ([manual](watching.md)). Neither is needed.
  The waits come from GitHub, together with the jobs that ended. All of that is for the page only. No decision depends on Prometheus or the database, and
  nothing waits for them.
- **History of more than a day** ([manual](statistics.md)), only with `history` in the configuration: one row for each job and each VM in a PostgreSQL database.
  It is for people only: for the statistics, for what the machines of each profile did in the last 24 hours, for the cost of this month, and for the rest of these hours after a restart. No decision about VMs reads it, only the limits of section 4a do; nothing waits for it, and a fleet without it, or whose database is down, works the same.
  - **A copy of the status:** twice a minute the controller that leads writes what is new in its own status. The status has the jobs of 24 hours, also after a restart, so whatever
    the database missed for less than a day is added later, without a queue that could be lost.
  - **What is not known does not replace what was known.** A new controller does not know the price or the variant of a VM any more, but the row still has it. The kind of
    machine of a job is that of its VM, whose name is within the name of its runner. GitHub does not know it, so what happened before the database was there has none.
  - **Statistics are calculated by the database,** so the controller needs little memory for a year of jobs. A changed run time is found by comparing a job
    only with itself on the same kind of machine: otherwise a faster machine would look like a faster job.
  - **The page of the statistics** exists only with a database. It is written by the controller like the others, and each choice is an address. It has the middle value and not the average,
    because a few very slow jobs would hide what is usual. A week or a month that is not over is compared with the same part of the one before; otherwise each would begin with good news.
  - **Whether `job_time` is still right** is in the metrics, calculated from the history of 28 days: the run time of the jobs that run often, at most 200 series, and the speed of each machine
    next to its setting. The controller that leads calculates it once an hour, with a limit of a minute, and `/metrics` only shows the last result. No decision uses it: whoever sees that a
    machine has changed changes the setting.
  - **The address with the password** is in a file, and never in the log or in an error.
- **Jobs outside the fleet** ([manual](elsewhere.md)), only with `elsewhere` in the configuration: those of the same repositories on GitHub's own runners and at other providers.
  - **A reader of its own** (`internal/elsewhere`), which the core does not know. Its result is a separate part of the status, so these jobs cannot get into the numbers, waits,
    costs, limits or metrics of the fleet, and they have a table of their own. Only the page puts their costs below those of the fleet, with a sum of each and one of both.
  - **The fleet's calls come first:** it asks once a minute, with the mark (ETag) of the last answer, because GitHub does not count an answer that is still the same. It has a limit of
    calls, and stops while GitHub allows fewer than 2000 more in the hour.
  - **How many calls it takes** is in the metrics, with those that GitHub still allows, for the App that looks and for that of the fleet. The jobs themselves are not.
  - **Repositories that cannot use the fleet** can be looked at too. They are never given to the core, so nothing can start for them. A second GitHub App should ask, because the first one
    may administer each repository that it sees; and then its calls are its own. Its key is read only when it is needed, so the fleet works without it. The token for looking can only
    read, whichever App it is.
  - **Workflow runs without jobs:** GitHub made the job of a run 11 minutes late once, and the page showed nothing. The reader sees such runs anyway, so the page names those that are `queued` without a job
    for 2 minutes. They are for people only: no decision and no number knows them.
  - **Free minutes** are decided for each job and kept with it, so that a changed number does not rewrite the past. The history has the sum of the month, and the jobs of the last 24 hours are known without it: they are
    put in the order of their ends, and those within the number are free. The row keeps the price of the list, which is then what was saved. While the history does not answer, nothing changes for jobs that are decided,
    and new ones have their price until it does.
  - **What section 4a needs of it:** how many jobs and minutes a place has. Decisions about VMs never look at it.
  - **After a restart** the database says until when every workflow run was read, so only later ones cost a call. Without a database those of 24 hours are read again.
  - **Places and prices are in the configuration.** The code knows only GitHub's own runners, and that the standard ones are free in a public repository. The list of runs says if it is one. That is
    kept with each job, because a repository can change. A machine of one's own is known by the name of its runner, and its icon is a file of the installation: a page shows it as a picture, in which no
    script runs. The providers that the program knows (Ubicloud, Sengi) have their logos without any setting. Jobs without a place get the one that a later configuration has for them. Jobs that an earlier version saved without it get it once, from what the repository is then.
- **Estimated costs of the last 24 hours** ([manual](watching.md#what-it-costs)), for people only. They are calculated anew each time from three things: when each VM existed (the clouds),
  which jobs ran on it (GitHub), and what it cost for an hour. Only the last one is lost in a restart when the VM is gone, so it is in the database, and a metric for each VM, which the controller reads back from
  Prometheus. A job pays for one slot, however many of the others are in use. The rest of the VM is unused, and the page shows how much that is, because it is what the settings can change.
  Hours without a known price are named and never counted as free. The counters for longer times are added up while the controller runs.
  With a database there is also a forecast for today and this month: what was spent, and what each hour that is left usually costs. The rule is simple on purpose, so that one sentence explains it.
- **The page gets its new content with a script** of its own, so an update of the controller does not leave the error page of a browser behind. It
  is the only script: it is within the page, the browser accepts no other, and it only talks to the controller. Without scripts the page works
  too. A new controller knows little at first, so it says that it is starting, for 2 minutes at most, and an open page keeps what the one before it said. The page also has a mark of
  its style and script. If that changes, the script loads the page as a whole, because an open page would show new content with the old look.
- **Before switching** the page shows the whole definition of every variant: its candidates in their order and tiers, slots and memory per
  job. It cannot edit them.
- **Switching a variant and changing settings** are the only actions on the status page that change something. They need `choices` in the configuration and
  a password from a file; without both, the page is read-only. Requests that another web page sends are refused. Every switch and every
  change is a line in the log, with the old and the new value.
- **The login** ([manual](watching.md#the-login)) is one password and no accounts: the database is optional and only for history, and nobody should be locked out because it is down. A proxy that
  signs people in can still stand in front.
  - **Nothing is stored.** The cookie says until when it is valid, 7 days, and is signed with a key that is calculated from the password and the name of the fleet. So a login survives an update
    and is valid at the old and the new controller. The price: a single login cannot be ended from here. Signing out only makes the browser forget it, and a new password ends all of them.
  - **The key is slow to calculate** (PBKDF2), because whoever has a cookie can try passwords without asking the controller. After a wrong password nobody can sign in for two seconds.
  - **The cookie** is not readable for scripts and not sent with forms of other web pages. It is `Secure` if the connection or the proxy in front says that it is encrypted; without encryption browsers would drop it.
  - **Looking needs the login only with `login_to_read`,** because of [earlier versions](#earlier-versions). Then every path needs it that is not in a short list, so a new page cannot be forgotten.
    In the list are those for programs, `/metrics`, `/mcp` and `/healthz`, which cannot sign in.
  - **An open page** whose login has ended gets the login in place of its content, with another mark of its style, so its script loads the page as a whole and the person sees the login.
- **MCP server:** read-only, on the same internal port, from the same data as the status page, so that an AI assistant can
  answer why a job waits or how many VMs run. It has no tool that changes anything. It refuses what another web page sends through
  somebody's browser.
- **Nothing listens** without `status` in the configuration. There is no encryption, so it belongs on an
  internal network.
- **Dry run:** `run -dry-run` is the real controller with an imagined cloud and imagined runners ([manual](dry-run.md)). A scale set has only
  one session, and creating one changes the repository, so the demand comes from GitHub's REST API: the jobs that wait or run and have a
  label. An imagined runner keeps its job until the real one ends. It needs only the right to read, and no account in the cloud.
- **Images:** CI publishes the controller image of every commit on `main` whose checks passed to `ghcr.io/michalwy/runner-fleet`
  (linux/amd64), tagged `0.0.<number of the CI run>` and with the full commit SHA, and labelled with that SHA and the repository. No tag is
  ever moved, also not by a second run. Releases get higher numbers, from 0.1.0. A fleet may follow the newest tag by itself, so a commit
  on `main` has to work with the VM images that are already in use.
- **Update:** replace the controller at any time. Running jobs go on, because the VMs do not need it. The new one may start
  before the old one stops, because of the lock in section 3.
- **If it fails**, jobs wait at GitHub. The way back is the label: `runs-on: ${{ vars.CI_RUNNER || 'ubuntu-24.04' }}`. Jobs that
  already wait have to be started again.

## 9. Tests

| What | How |
|---|---|
| Policy | Table tests and random sequences: never above `max_vms`, no VM with a job is deleted, every waiting job gets a runner in the end, no VM lives forever |
| Controller | Against a pretended GitHub and a pretended cloud (`internal/pretend`) that speak the real protocols, are as slow as the real ones, and can fail, have no capacity and take VMs back; also restarts at every step. The clock is pretended too, so hours pass in milliseconds |
| Agent, isolation | On the CI machine itself: start jobs, and prove what a job can **not** reach. The same questions without the firewall must be answered |
| Simulator | `runner-fleet simulate`: replays a list of real jobs through the policy and prints cost, waiting time and VM hours for different settings ([how to](simulate.md)) |
| Real cloud | Never in CI, because it costs money. A script for one manual run before a release |

## 10. What we measured

### Speed of the VMs

One real test suite (integration tests with a database, browser tests, static checks), 2 vCPUs and 4 GB per job, Google Cloud,
December 2026. Time against a hosted runner with 2 vCPUs. **One VM per row**, so differences below 10 % mean nothing.

| VM | Jobs at once | Time per job |
|---|---|---|
| n4d-standard-2 | 1 | 1.09 |
| n4d-standard-4 | 1 / 2 | 0.99 / 1.15 |
| c2d-standard-2 | 1 | 1.32 |
| c2d-standard-4 | 1 / 2 | 1.12 / 1.36 |
| n4-standard-4 | 1 / 2 | 1.36 / 1.49 |
| n4-standard-8 | 1 / 4 | 1.19 / 1.50 |

- From the request until the VM answered: 30 to 45 seconds. A stopped VM was not faster.
- Every job ran within a limit of 4 GB of memory, none was killed for it.
- How often Spot VMs are taken back, and their price, differ a lot between machine types and from week to week. That is why the
  candidates are configuration and not code, and why `choose_by` can ask for the prices.

### Assumptions (milestone 0)

One private repository of a personal account, one e2-medium in Belgium, scale set client v0.5.0, December 2026.

| Question | Answer |
|---|---|
| Scale sets in a repository of a personal account | Work, with a GitHub App that has *Administration: write* and *Actions: write* |
| Job assigned after it was queued | 3 seconds |
| Job withdrawn when no runner comes | After 5 minutes, then assigned again; 3 assignments seen |
| Runner that comes 0, 30, 60, 90, 120 or 300 seconds late | Got its job every time, the last one after a second assignment |
| Capacity 0, then 1 | Not assigned for 3 minutes, then assigned after 0.3 seconds |
| VM ready, from the request | Agent after 42 to 49 seconds, runner installed after 83 to 91 seconds (2 VMs) |
| Order to the VM | Median 1.8 seconds, at most 2.5 (50 orders) |
| Change of the metadata finished | Median 4.6 seconds, at most 6.0 (50 orders) |
| Report from the VM | Median 0.4 seconds, at most 0.5 (12 reports, the time between our questions included) |
| Largest value | 262,144 bytes pass and 262,145 are refused, in both directions |
| GitHub notices a runner that is gone without a word | After 9.4 to 9.7 minutes (killed runners and a deleted VM) |
| GitHub notices a runner that was stopped politely | After 4.5 seconds, as a failed job (one test) |
| Removing the lost runner through the API, to be faster | Refused while GitHub believes that the job is running |
| Repeating one job while its run goes on | Refused |
| Repeating two lost jobs of one run | The second one only after the attempt of the first, and only by its new id |
| A real failure in the same run | Was not repeated |
| Deleting a VM with a running job | Took 86 seconds, because the agent did not stop its runner |

### The first real job (milestone 1)

One job on one new Spot VM, December 2026.

| Question | Answer |
|---|---|
| A candidate without capacity | The next one was tried at once and worked |
| VM ready, from the request | After 47 seconds, runner installed |
| Controller knew that the job had started, from its order | After 37 seconds. By GitHub's times the job began after 10: the controller read the report only every 30 seconds once the order was answered. Now it goes on reading every 7 seconds until the job has begun |
| Our part of these 10 seconds | On a machine of CI with nothing in memory: container 0.5 seconds, its Docker 0.6, the runner's program 0.3. The order itself takes about 2. The rest is the runner that connects to GitHub and gets its job |
| End | The job succeeded, and the VM was deleted after its idle time |

### The first try at AWS

A separate controller and a few small Spot VMs, December 2026.

| Question | Answer |
|---|---|
| Permissions of [docs/aws.md](aws.md) | Enough for all of this. The role of a VM reaches only its own mailbox |
| `build-aws.sh` and its image | Work |
| Web identity | A token from Google's metadata server is accepted: the controller needs no stored key |
| VM ready, from the request | About as fast as at Google, or a little slower |
| First job on a new VM, from the order to its runner | Several times slower than the next job on the same VM. See below, also for what helps |
| Isolation from the metadata service | Works |
| AWS takes a Spot VM back | The controller knows it well before the end, and the job is started again on a new VM in another zone. Its end was not waited for |
| The schedule | Terminates its VM some seconds after its time |
| Reason that EC2 gives for a VM that was taken back | Not seen: the controller deleted the VM a moment before AWS did, so it says that the user did it |

**Not tried yet:** local disks, more than one region, on-demand VMs, and a real lack of capacity.

**The slow first job** is the disk. The disk of a new VM is filled from the image only when a part of it is read for the first time,
and [AWS says](https://docs.aws.amazon.com/ebs/latest/userguide/initalize-volume.html) that such reads are slow. The start of a container reads a lot: the job
image, the runner and its Docker. Nothing is pulled from a registry. At Google the first job does not wait like that.

So a service of the image reads these files as soon as the disk can be read, 64 at once and in the order in which they are needed
(`runner-fleet-agent -read-ahead`). It runs only at AWS, and nothing waits for it. A trial version of it, started later than that by the user data, on one m7i.large each:

| From the start of the kernel | Without | With |
|---|---|---|
| Docker and the agent run | 51 s | 38 s |
| First container, its Docker and the program of the runner, from the order | 36 s | 1 s |

One reader got 7 MB a second from the new disk, 64 got about 80. AWS can also fill the disk at a fixed rate, but takes a price for each GB of the image and VM, which is more than a small Spot VM costs in the
minutes that it lives. The same start took 23 s and 4 s at Google (e2-standard-2).

**The schedule outlives its VM** when the controller deletes the VM earlier, which is the usual case. That is intended: it ends by itself at its time, asks EC2 to terminate a VM
that is gone, and does no harm. Deleting it would need one more permission.

## 11. Milestones

Each one ends with something that can be shown. Milestones 2 and 3 are built at the same time, and neither waits for experience with
real VMs. What a real fleet shows is fixed when it shows.

0. **Try the assumptions.** *Done, December 2026.* A throwaway program and one VM: the scale set client with a repository of a
   personal account, how long GitHub waits for a runner, the delay of the mailbox, repeating one job. The results are in section 10.
1. **Smallest useful version.** *Built and in use, December 2026.* One repository, one profile, Google, Spot or not: scale up from zero, pack,
   reuse, delete, limits, restart, falling back to other candidates. Policy tests, simulator, isolation tests.
2. **Several repositories and lost jobs.** Several repositories with sharing and priorities, several profiles, repeating lost jobs.
   *Done when* the tests with random trouble pass for a fleet of several repositories and every lost job gets its result.
3. **Watching and switching.** Metrics, status page, variants and their store, MCP server, dry run, documentation for others.
4. **First tagged release.** Only after a real repository has used it on real VMs and no VM was left behind.
5. **A second cloud: AWS** (section 6a). *Built and tried once with real VMs, December 2026.*
6. **A third cloud: Verda** (section 6b). *Built with a pretended one, December 2026.*
7. **Free minutes elsewhere** (section 4a). *Order and limits are built, December 2026.* Needs of single jobs get no setting of their own: a kind of job
   covers them, and for a machine of its own its last place is a profile with `reuse: false`.
8. **Later, only if somebody needs it:** arm64, sizes per job instead of slots, VMs shared by profiles.

## 12. Open questions

1. Does the scale set client stay stable enough? It worked without a problem in the trial, so milestone 1 starts with it and
   keeps the REST fallback as an idea.
2. Does Sysbox run everything that real workflows do? CI installs the VM image's software on Ubuntu 24.04 and runs a container inside
   of a job container, but no real workflow.
3. How does somebody else get the VM image? For now with a build script for their own project (`images/vm/build.sh`). A public image
   would be easier for them.
4. *Answered.* "Repeat all failed jobs" includes the jobs of a matrix that GitHub cancelled because another one failed (`fail-fast`). GitHub's
   documentation does not say it, but it was so when the first user of runner-fleet tried it on 27 December 2026. The controller already counted on it. Only if
   another job of the run failed by itself, one lost job is repeated alone, and what was cancelled stays so.
