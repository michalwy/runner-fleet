# Trial for milestone 0

A throwaway program. It tests the assumptions that [`docs/design.md`](../../docs/design.md) marks as *to verify*, and is
not part of the tool.

It needs a private test repository with the workflows from `workflows/`, a GitHub App installed only there, and a Google
project for tests. It creates one small VM, so it runs **only by hand and only after somebody agreed to the cost**.

| Command | What it does |
|---|---|
| `milestone0 first` | Tries the assumptions, prints one JSON line per event, writes `results.json`, removes what it created |
| `milestone0 second` | Tries how GitHub can learn sooner that a job is lost |
| `milestone0 third` | Repeats the polite stop of a runner, because in the second run the runner ignored the signal |
| `milestone0 cleanup` | Removes the VM and the scale sets of an interrupted run; safe to repeat |

`go test ./...` runs all of it against a pretended GitHub and a pretended Google, in seconds and without a network.

## Limits

- One VM at a time, deleted by the program, and by Google after two hours whatever happens to the program.
- The program stops after 75 minutes and cleans up; the workflow stops it after 90.
