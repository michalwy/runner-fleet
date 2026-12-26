"""The agent of the trial: takes orders from the VM's metadata, writes reports into the guest attributes."""

import json
import os
import signal
import subprocess
import threading
import time
import urllib.error
import urllib.request

METADATA = os.environ.get("TRIAL_METADATA", "http://metadata.google.internal/computeMetadata/v1")
RUNNER = os.environ.get("TRIAL_RUNNER", "/opt/runner")
WORK = os.environ.get("TRIAL_WORK", "/srv/runners")
RELEASE = os.environ.get("TRIAL_RELEASE", "/tmp/trial-release")
USER = os.environ.get("TRIAL_USER", "runner")

lock = threading.Lock()
state = {"seq": 0, "received": 0, "runners": {}}
processes = {}
interrupted = set()


def request(path, method="GET", data=None):
    req = urllib.request.Request(METADATA + path, data=data, method=method, headers={"Metadata-Flavor": "Google"})
    return urllib.request.urlopen(req, timeout=120)


def report(pad=0):
    with lock:
        body = dict(state, runners=dict(state["runners"]), ready=os.path.exists(RUNNER + "/.ready"))
        body["written"] = time.time()
        if pad:
            body["pad"] = ""
            body["pad"] = "x" * (pad - len(json.dumps(body)))
        try:
            request("/instance/guest-attributes/trial/report", "PUT", json.dumps(body).encode()).read()
            state.pop("refused", None)
        except urllib.error.HTTPError as e:
            state["refused"] = "%d with %d bytes" % (e.code, len(json.dumps(body)))
            print("report refused:", state["refused"], flush=True)


def start(name, jit):
    home = os.path.join(WORK, name)
    subprocess.run(["cp", "-rl", RUNNER, home], check=True)  # links: a copy would take longer than the runner's start
    options = {}
    if USER:
        subprocess.run(["chown", "-R", USER, home], check=True)
        options = {"user": USER, "group": USER}
    env = {"PATH": os.environ["PATH"], "HOME": home, "ACTIONS_RUNNER_INPUT_JITCONFIG": jit}
    if "TRIAL_FAKE" in os.environ:
        env["TRIAL_FAKE"] = os.environ["TRIAL_FAKE"]
    p = subprocess.Popen(["./run.sh"], cwd=home, env=env, start_new_session=True, **options)
    processes[name] = p
    with lock:
        state["runners"][name] = "running"

    def watch():
        code = p.wait()
        with lock:
            state["runners"][name] = "exit %d" % code
        report()

    threading.Thread(target=watch, daemon=True).start()


def interrupt(name):
    # A polite stop, as the agent would do it when the cloud takes the VM back.
    os.killpg(processes[name].pid, signal.SIGINT)


def kill(name):
    # Every process of the runner, at once and without a goodbye, as if the VM had gone.
    subprocess.run(["pkill", "-KILL", "-s", str(processes[name].pid)])


def apply(orders):
    for name, jit in orders.get("runners", {}).items():
        if name not in processes:
            start(name, jit)
    for name in orders.get("interrupt", []):
        if name in processes and name not in interrupted:
            interrupted.add(name)
            interrupt(name)
    for name in orders.get("kill", []):
        if name in processes and processes[name].poll() is None:
            kill(name)
    if orders.get("release"):
        open(RELEASE, "w").close()


def announce_ready():
    while not os.path.exists(RUNNER + "/.ready"):
        time.sleep(0.2)
    report()


def main():
    signal.signal(signal.SIGHUP, signal.SIG_IGN)
    # The startup script starts the agent in the background, where bash lets it ignore SIGINT. The runners would inherit
    # that, and a polite stop would do nothing.
    signal.signal(signal.SIGINT, signal.default_int_handler)
    os.makedirs(WORK, exist_ok=True)
    report()
    threading.Thread(target=announce_ready, daemon=True).start()
    etag = "0"
    while True:
        try:
            with request("/instance/attributes/orders?wait_for_change=true&timeout_sec=60&last_etag=" + etag) as r:
                received = time.time()
                body, etag = r.read(), r.headers["ETag"]
        except OSError as e:
            print("metadata:", e, flush=True)
            time.sleep(1)
            continue
        orders = json.loads(body)
        if orders["seq"] <= state["seq"]:
            continue
        with lock:
            state["seq"], state["received"] = orders["seq"], received
        time.sleep(orders.get("report_after", 0))
        report(orders.get("report_size", 0))
        before = len(processes)
        apply(orders)
        if len(processes) > before:
            report()


main()
