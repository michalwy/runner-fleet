"""Pretends to be the runner: takes one job from the pretended GitHub and does what its script says."""

import os
import time
import urllib.request

url = os.environ["TRIAL_FAKE"] + "/runner/" + os.environ["ACTIONS_RUNNER_INPUT_JITCONFIG"]
job = urllib.request.urlopen(url)  # stays open: when it breaks, the pretended GitHub has lost the runner
script = job.readline().decode().strip()
while script == "hold" or script == "keep" and not os.path.exists(os.environ["HOME"] + "/../../release"):
    time.sleep(0.02)
urllib.request.urlopen(url + "/" + ("failure" if script == "fail" else "success"), data=b"").read()
