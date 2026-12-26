# Pretends to be the job image: the configuration of the runner is a shell script.
FROM docker.io/library/busybox:1.38
ENTRYPOINT ["sh", "-c", "eval \"$ACTIONS_RUNNER_INPUT_JITCONFIG\""]
