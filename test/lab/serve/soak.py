#!/usr/bin/env python3
"""The soak of "sidera serve" (.specs/sidera-serve-soak.md): people who ask for
runs through the pages, programs that do over the API, faults at random, and the
checks of section 5.

It acts on the machines of the LXD project sidera-serve-lab only, by name. What
it sees goes to .soak/RUN/: log, faults.jsonl, status.json (each minute) and
report.json. A break of a hard check stops it, and leaves everything standing.
"""

import argparse
import contextlib
import http.cookiejar
import json
import os
import random
import re
import secrets as tokens
import signal
import ssl
import subprocess
import sys
import threading
import time
import urllib.error
import urllib.parse
import urllib.request

import checks
import hook

HERE = os.path.dirname(os.path.abspath(__file__))
PROJECT = "sidera-serve-lab"
BASE = "https://10.242.0.20"
PGS = {"pg1": "10.242.0.11", "pg2": "10.242.0.12", "pg3": "10.242.0.13"}
WEBS = ["web1", "web2"]
WORKERS = ["wk1", "wk2", "wk3"]
TARGETS = {f"t{i}": f"10.242.0.{50 + i}" for i in range(1, 17)}
HARD = {"ledger", "ensured", "events", "audit", "secrets", "once", "schedule", "told"}
STEPS = {"ledger": (30, 1), "state": (30, 1), "long": (6, 20), "broken": (1, 1)}
# Where the notices go: this machine, on the network of the lab.
HOOK = ("10.242.0.1", 8444)
# The voyage "state" at each minute, applied and simulated, with the rights of
# the program "clock". People and programs leave its two targets alone.
CLOCKS, CLOCK_FIRST = {"minutely": "apply", "look": "simulate"}, 14
OVER = ("succeeded", "failed", "aborted", "refused")


class Away(Exception):
    """A machine or the database does not answer, as under a fault."""


def lxc(*args, timeout=60, text=None):
    """lxc in the project of the lab; Away if it fails."""
    try:
        r = subprocess.run(["lxc", "--project", PROJECT, *args], capture_output=True, text=True, timeout=timeout,
                           **({"input": text} if text else {"stdin": subprocess.DEVNULL}))
    except subprocess.TimeoutExpired as e:
        raise Away(f"{args[:3]}: no answer in {timeout} s") from e
    if r.returncode:
        raise Away(f"{args[:3]}: {r.stderr.strip()[-300:]}")
    return r.stdout


def sh(machine, script, timeout=60):
    return lxc("exec", machine, "--", "sh", "-c", script, timeout=timeout)


def leader():
    """The member of PostgreSQL that takes writes."""
    for name in PGS:
        with contextlib.suppress(Away):
            if sh(name, "runuser -u postgres -- psql -At -c 'select pg_is_in_recovery()'", timeout=8).strip() == "f":
                return name
    raise Away("PostgreSQL has no leader")


def query(sql):
    """The rows of a query on the leader, as dicts."""
    out = lxc("exec", leader(), "--", "runuser", "-u", "postgres", "--", "psql", "-At", "-v", "ON_ERROR_STOP=1", "-d", "sidera", "-c",
              f"SET search_path TO sidera_serve; SELECT coalesce(json_agg(x), '[]') FROM ({sql}) x", timeout=60)
    return json.loads(out.split("\n", 1)[1])


def change(sql):
    """Changes something on the leader."""
    lxc("exec", leader(), "--", "runuser", "-u", "postgres", "--", "psql", "-qAt", "-v", "ON_ERROR_STOP=1", "-d", "sidera", "-c", f"SET search_path TO sidera_serve; {sql}", timeout=60)


class Person:
    """A user of the pages, with a session."""

    def __init__(self, soak, name, password):
        self.soak, self.name, self.password = soak, name, password
        self.open()

    def open(self):
        self.jar = http.cookiejar.CookieJar()
        context = ssl.create_default_context(cafile=f"{HERE}/.state/pki/ca.crt")
        self.web = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(self.jar), urllib.request.HTTPSHandler(context=context))

    def ask(self, path, form=None, timeout=20, quiet=False):
        """The status, the address after redirects and the page. A status of 0 is
        no answer. What a fault may cause is noted, to be judged later."""
        data = urllib.parse.urlencode(form).encode() if form is not None else None
        r = urllib.request.Request(BASE + path, data=data, headers={"Origin": BASE} if form is not None else {})
        try:
            with self.web.open(r, timeout=timeout) as a:
                status, url, body = a.status, a.url, a.read().decode()
        except urllib.error.HTTPError as e:
            status, url, body = e.code, e.url, e.read().decode(errors="replace")
        except (OSError, urllib.error.URLError, ssl.SSLError, EOFError) as e:
            status, url, body = 0, "", str(e)
        except Exception as e:  # http.client has more of them
            status, url, body = 0, "", repr(e)
        if (status == 0 or status >= 500) and not quiet:
            self.soak.failure(f"{'POST' if form is not None else 'GET'} {path}: {status} {body[:80]!r}")
        return status, url, body

    def sign_in(self):
        self.open()
        for _ in range(60):
            status, url, body = self.ask("/login", {"name": self.name, "password": self.password}, quiet=True)
            if status == 200 and "/login" not in url:
                return
            time.sleep(3)
        raise Away(f"{self.name} cannot sign in: {status} {body[-200:]}")

    def signed_in(self, url):
        """Notes a session that is gone, and makes another."""
        if url.startswith(BASE + "/login"):
            self.soak.broken("session", f"{self.name} was signed out")
            self.sign_in()
            return False
        return True


class Program:
    """A program that calls the API with a token."""

    def __init__(self, soak, name, token):
        self.soak, self.name, self.token = soak, name, token
        self.context = ssl.create_default_context(cafile=f"{HERE}/.state/pki/ca.crt")

    def open(self, path, body=None, timeout=20, **headers):
        """The answer as it comes; as urllib raises it if there is none."""
        headers = {k.replace("_", "-"): v for k, v in headers.items()} | {"Authorization": f"Bearer {self.token}"}
        data = json.dumps(body).encode() if body is not None else None
        if data:
            headers["Content-Type"] = "application/json"
        return urllib.request.urlopen(urllib.request.Request(BASE + "/api/v1" + path, data=data, headers=headers), timeout=timeout, context=self.context)

    def ask(self, path, body=None, **more):
        """The status and what the answer holds. A status of 0 is no answer."""
        try:
            with self.open(path, body, **more) as a:
                return a.status, json.load(a)
        except urllib.error.HTTPError as e:
            status, text = e.code, e.reason
            with contextlib.suppress(Exception):
                text = e.read().decode(errors="replace")
        except Exception as e:  # whatever cuts it
            status, text = 0, repr(e)
        if status == 0 or status >= 500:
            self.soak.failure(f"API {path}: {status} {text[:80]!r}")
        return status, text

    def start(self, voyage, mode, params, key):
        """Asks for a run until there is an answer, as a program should: with
        the same key. The number of the run, or None if the soak ends first."""
        body = {"mode": mode, "params": params}
        for _ in range(200):
            status, out = self.ask(f"/voyages/{voyage}/runs", body, Idempotency_Key=key)
            if status in (200, 201):
                return out["id"]
            if status not in (0, 429) and status < 500:
                self.soak.broken("request", f"the API did not accept a run: {status} {out[-200:]}")
                return None
            if self.soak.halt.wait(3):
                return None
        self.soak.broken("request", f"the API gave no answer to {key} in 200 tries")
        return None


# The process of a unit: its number, then what checks.FLOORS names, in its order.
MEASURE = (
    'p=$(systemctl show -p MainPID --value %s); echo "$p $(awk "/VmRSS/{print \\$2}" /proc/$p/status) $(ls /proc/$p/fd | wc -l)'
    ' $(ss -Htnp state established "( dport = :5432 )" | grep -c "pid=$p,")"'
)


class Soak:
    def __init__(self, minutes, seed, every):
        self.minutes, self.seed, self.every = minutes, seed, every
        self.dice = random.Random(seed)
        self.dir = f"{HERE}/.soak/{time.strftime('%Y%m%dT%H%M%S')}"
        os.makedirs(self.dir)
        self.lock = threading.RLock()
        self.start = time.time()
        self.over = threading.Event()  # no new load, no new faults
        self.halt = threading.Event()  # a hard break
        self.breaks, self.failures, self.windows, self.faults = [], [], [], []
        self.runs, self.accepted, self.unsure, self.denied, self.unsure_denied = {}, [], 0, 0, 0
        self.taken = {}  # first target of a run -> when it was asked for
        self.reruns = {}  # name of a run -> target -> steps that were done again
        self.busy = set()  # the machines that a fault has
        self.samples = {}
        self.ledgers = self.clashes = self.opened = 0
        self.follows = {"ended": 0, "again": 0}
        self.told = {}
        self.came = {}  # of the schedules, known at the end
        self.clocks, self.turned = {}, {}  # the schedules, and when they were turned on and off
        self.asked = {}  # name of a run that a program asked for -> the numbers that it was given
        self.asking = []  # the threads that ask over the API
        self.values = {}
        self.log_file = open(f"{self.dir}/log", "a", buffering=1)

    # --- What is written down -------------------------------------------------

    def log(self, text):
        line = f"{time.strftime('%H:%M:%S')} {text}"
        with self.lock:
            print(line, flush=True)
            self.log_file.write(line + "\n")

    def broken(self, check, text):
        with self.lock:
            if any(b["check"] == check and b["text"] == text for b in self.breaks):
                return
            self.breaks.append({"at": time.time(), "check": check, "text": text})
        self.log(f"BREAK {check}: {text}")
        if check in HARD:
            self.halt.set()
            self.over.set()

    def failure(self, what):
        with self.lock:
            self.failures.append((time.time(), what))

    # --- Setting up through the pages -----------------------------------------

    def prepare(self):
        state = f"{HERE}/.state/people.json"
        first = open(f"{HERE}/.state/first").read().strip()
        if os.path.exists(state):
            people = json.load(open(state))
        else:
            people = {n: tokens.token_urlsafe(18) for n in ["admin", "ann", "bob", "cleo", "dan", "eve", "viewer"]}
            admin = Person(self, "admin", first)
            admin.sign_in()
            self.must(admin.ask("/password", {"old": first, "new": people["admin"], "again": people["admin"]}))
            for name in list(people)[1:]:
                self.must(admin.ask("/users", {"name": name, "password": "first " + people[name]}))
            ids = {u["name"]: u["id"] for u in query("SELECT id, name FROM users")}
            for name in list(people)[1:]:
                role = "viewer" if name == "viewer" else "operator"
                on = re.search(r'<option value="([^"]+)">everything', admin.ask("/people")[2])[1]
                self.must(admin.ask("/grants/add", {"who": f"user {ids[name]}", "role": role, "on": on}))
                p = Person(self, name, "first " + people[name])
                p.sign_in()
                self.must(p.ask("/password", {"old": p.password, "new": people[name], "again": people[name]}))
            self.must(admin.ask("/projects", {"name": "ops", "url": "ssh://git@10.242.0.40/home/git/ops.git", "branch": "main"}))
            self.must(admin.ask("/fleets", {"name": "targets", "project": ""}))
            for name, address in TARGETS.items():
                self.must(admin.ask("/fleets/1/put", {"kind": "host", "name": name, "address": address, "user": "root"}))
            self.approve(admin)
            for name, (steps, pace) in STEPS.items():
                entry = "ledger" if name == "long" else name
                self.must(admin.ask("/voyages", {"name": name, "project": "1", "file": "main.star", "entry": entry, "fleet": "1", "limit": "",
                                                 "params": f"steps={steps}\npace={pace}" + ("\ndetach=true" if name == "long" else "")}))
            with open(os.open(f"{HERE}/.state/programs.json", os.O_CREAT | os.O_WRONLY | os.O_TRUNC, 0o600), "w") as f:
                json.dump({n: self.program(admin, n, on) for n in ("build", "portal")}, f)
            # last: a setup that stopped half way needs a new lab, not a second try on it
            with open(os.open(state, os.O_CREAT | os.O_WRONLY, 0o600), "w") as f:
                json.dump(people, f)
        self.people = [Person(self, n, people[n]) for n in people if n not in ("admin", "viewer")]
        self.admin, self.viewer = Person(self, "admin", people["admin"]), Person(self, "viewer", people["viewer"])
        for p in [*self.people, self.admin, self.viewer]:
            p.sign_in()
        self.programs = [Program(self, n, t) for n, t in json.load(open(f"{HERE}/.state/programs.json")).items()]
        self.approve(self.admin)
        self.voyages = {v["name"]: v["id"] for v in query("SELECT id, name FROM voyages")}
        self.wind()
        self.tell()
        # what a run before this one left is not counted
        self.before = {
            "run": query("SELECT coalesce(max(id), 0) AS n FROM runs")[0]["n"],
            "audit": query("SELECT coalesce(max(id), 0) AS n FROM audit")[0]["n"],
            "told": checks.missing(*self.telling()),
        }
        self.earlier = {n[0] for n in self.telling()[1] if n[4] == "sent"}
        read = lambda f: open(f"{HERE}/{f}").read().strip()
        self.values = {f"the password of {n}": p for n, p in people.items()}
        self.values |= {f"the token of {p.name}": p.token for p in self.programs}
        self.values |= {"the first password": first, "the password of the database": read("secrets/sidera.password"),
                        "the password of the web role": read("secrets/sidera_web.password"), "the key of the state": read(".state/pki/state.key"),
                        "the SSH key": read(".state/pki/ssh").split("\n")[2], "the secret of the webhook": read(".state/pki/hook.secret")}

    def wind(self):
        """Makes the schedules, if this lab has none yet."""
        self.clocks = {c["name"]: c["id"] for c in query("SELECT id, name FROM schedules")}
        if self.clocks:
            return
        self.must(self.admin.ask("/programs", {"name": "clock"}))
        number = query("SELECT id FROM users WHERE name = 'clock'")[0]["id"]
        self.must(self.admin.ask("/grants/add", {"who": f"user {number}", "role": "operator", "on": f"voyage {self.voyages['state']}"}))
        for name, mode in CLOCKS.items():
            self.must(self.admin.ask(f"/voyages/{self.voyages['state']}/schedules", {
                "name": name, "spec": "* * * * *", "zone": "Europe/Rome", "mode": mode, "program": number, "late": 60, "params": f"name=clock-{name}\nfirst={CLOCK_FIRST}"}))
        self.clocks = {c["name"]: c["id"] for c in query("SELECT id, name FROM schedules")}

    def tell(self):
        """Listens for the notices, and makes the rule for them, if this lab has
        none yet."""
        secret = open(f"{HERE}/.state/pki/hook.secret").read()
        self.hook = hook.Hook(HOOK, f"{HERE}/.state/pki/hook.crt", f"{HERE}/.state/pki/hook.key", secret, random.Random(self.seed))
        if not query("SELECT id FROM rules"):
            data = [("on", "account"), ("event", "failed"), ("event", "succeeded"), ("channel", "hook"), ("addresses", "")]
            self.must(self.admin.ask("/rules", data))

    def telling(self):
        """How runs ended, the messages about them, and what was not told yet."""
        over = query(f"""SELECT voyage_id AS v, CASE state WHEN 'succeeded' THEN 'succeeded' ELSE 'failed' END AS e, count(*) AS n
            FROM runs WHERE state IN {OVER} AND NOT cancel GROUP BY 1, 2""")
        notices = query("SELECT key, voyage_id AS v, event AS e, held, state, extract(epoch FROM next_at) AS next FROM notices WHERE run IS NOT NULL")
        held = query("SELECT voyage_id AS v, event AS e, held AS n FROM told")
        return ({(r["v"], r["e"]): r["n"] for r in over}, [(n["key"], n["v"], n["e"], n["held"], n["state"], n["next"]) for n in notices],
                {(r["v"], r["e"]): r["n"] for r in held})

    def hurry(self):
        """Has the hour pass in which a place hears of an event once, as if the
        soak took weeks."""
        with contextlib.suppress(Away, subprocess.SubprocessError):
            change("UPDATE told SET at = at - interval '1 hour'")

    def judge_told(self):
        """The runs have ended. What is due may come for as long as a try that failed waits."""
        ended, notices, held = self.telling()
        with self.hook.lock:
            got, wrong = dict(self.hook.got), list(self.hook.wrong)
            self.told = {"messages": len(notices), "due": sum(n[4] == "due" for n in notices), "refused": self.hook.refused, "came_twice": sum(n > 1 for n in got.values())}
        for text in [*wrong, *checks.told(ended, notices, held, self.before["told"], {*got, *self.earlier}, time.time())]:
            self.broken("told", text)

    def turn(self, action):
        """Turns the schedules on or off, however long the pages take to answer."""
        for name, number in self.clocks.items():
            for _ in range(100):
                if self.admin.ask(f"/schedules/{number}/{action}", {})[0] == 200:
                    break
                time.sleep(3)
            else:
                self.broken("lab", f"the schedule {name} cannot be turned {action}")
        self.turned[action] = time.time()

    def program(self, admin, name, on):
        """Adds a program that may run everything, and gives its token."""
        self.must(admin.ask("/programs", {"name": name}))
        number = query(f"SELECT id FROM users WHERE name = '{name}'")[0]["id"]
        self.must(admin.ask("/grants/add", {"who": f"user {number}", "role": "operator", "on": on}))
        answer = admin.ask(f"/programs/{number}/tokens", {"name": "soak", "days": 30, "networks": ""})
        self.must(answer)
        return re.search(r"sidera_\w+", answer[2])[0]

    def must(self, answer):
        status, url, body = answer
        if status != 200:
            sys.exit(f"setting up: {status} {url}: {re.sub('<[^>]+>', ' ', body)[-600:]}")

    def approve(self, who):
        """Has the newest commit found and approved."""
        commit = subprocess.run(["git", "ls-remote", "ssh://git@10.242.0.40/home/git/ops.git", "main"], capture_output=True, text=True, check=True, timeout=30,
                                env=os.environ | {"GIT_SSH_COMMAND": f"ssh -i {HERE}/.state/pki/ssh -o IdentitiesOnly=yes -o UserKnownHostsFile={HERE}/.state/known_hosts"}).stdout.split()[0]
        who.ask("/projects/1/look", {})
        for _ in range(90):
            with contextlib.suppress(Away):
                if query(f"SELECT 1 AS n FROM revisions WHERE commit = '{commit}'"):
                    break
            time.sleep(2)
        base = query("SELECT approved FROM projects WHERE id = 1")[0]["approved"]
        if base == commit:
            return
        status, _, _ = who.ask("/projects/1/approve", {"commit": commit, "base": base})
        self.log(f"commit {commit[:12]} approved: {status}")

    # --- The load -------------------------------------------------------------

    def load(self):
        """Keeps two to eight runs under way."""
        want, changed, number, renewed = 4, time.time(), 0, time.time()
        while not self.over.is_set():
            with self.lock:
                going = sum(r["state"] in ("queued", "running", "asked") for r in self.runs.values())
            if time.time() - changed > 240:
                want, changed = self.dice.randint(2, 8), time.time()
            if time.time() - renewed > 4 * 3600:  # a session ends after 8 hours
                for p in [*self.people, self.admin, self.viewer]:
                    p.sign_in()
                renewed = time.time()
            if going < want:
                number += 1
                self.request(f"r{int(self.start)}-{number}")
            if self.dice.random() < 0.02:
                self.refused()
            self.over.wait(self.dice.uniform(1, 4))

    def request(self, name):
        who = self.dice.choice(self.people)
        voyage = self.dice.choices(list(STEPS), [5, 3, 2, 0.5])[0]
        first = self.free()
        if first is None:
            return
        mode = "simulate" if self.dice.random() < 0.1 else "apply"
        if self.dice.random() < 0.4:
            program, twice, how = self.dice.choice(self.programs), self.dice.random() < 0.3, self.dice.choice([None, "wait", "stream"])
            self.taken[first] = time.time() + 600  # until it has an answer
            t = threading.Thread(target=self.guard, args=(lambda: self.over_api(program, voyage, mode, name, first, twice, how),), daemon=True)
            self.asking.append(t)
            t.start()
            return
        status, url, body = who.ask(f"/voyages/{self.voyages[voyage]}/runs", {"mode": mode, "p.name": name, "p.first": first})
        m = re.fullmatch(re.escape(BASE) + r"/runs/(\d+)", url)
        if m:  # accepted, also if the page after the redirect did not come
            self.accepted.append(int(m[1]))
            self.taken[first] = time.time()
            if self.dice.random() < 0.15:
                threading.Thread(target=self.follow, args=(who, int(m[1])), daemon=True).start()
        elif status == 200:
            who.signed_in(url)
        elif status in (0,) or status >= 500:
            self.unsure += 1
            self.taken[first] = time.time()
        else:
            self.broken("request", f"a run was not accepted: {status} {re.sub('<[^>]+>', ' ', body)[-200:]}")

    def over_api(self, program, voyage, mode, name, first, twice, how):
        """A program asks for a run, now and then twice at once with one key, as
        after an answer that it did not wait for, and may follow it."""
        given = []
        ask = lambda: given.append(program.start(self.voyages[voyage], mode, {"name": name, "first": first}, name))
        both = [threading.Thread(target=ask) for _ in range(2 if twice else 1)]
        for t in both:
            t.start()
        for t in both:
            t.join()
        self.taken[first] = time.time()
        given = [g for g in given if g is not None]
        if not given:
            self.unsure += 1
            return
        with self.lock:
            self.asked[name] = given
            self.accepted.append(given[0])
        if how:
            # not in the threads that the end waits for: a run may take long
            threading.Thread(target=self.guard, args=(lambda: self.follow_api(program, given[0], how),), daemon=True).start()

    def follow_api(self, program, run, how):
        """Waits for the end of a run, or reads its events as they come. Both go
        on after a break, and in the end nothing may be missing."""
        seen, deadline = [], time.time() + 1800
        while time.time() < deadline and not self.halt.is_set():
            if how == "wait":
                status, out = program.ask(f"/runs/{run}?wait=50", timeout=70)
                if status == 200 and out["state"] in OVER:
                    self.follows["ended"] += 1
                    return
                if status == 404:
                    self.broken("once", f"run {run} is gone")
                    return
            else:
                with contextlib.suppress(Exception):  # whatever cuts it, a program connects again
                    with program.open(f"/runs/{run}/events", timeout=60, Accept="text/event-stream", **({"Last_Event_ID": seen[-1]} if seen else {})) as a:
                        end, new = False, None
                        for line in a:
                            if line.startswith(b"id: "):
                                new = line[4:].decode().strip()
                            elif line == b"\n" and new:  # only a whole event counts
                                seen.append(new)
                                new = None
                            end = end or line.startswith(b"event: end")
                            if end and line.startswith(b"data: "):
                                if json.loads(line[6:])["state"] in OVER:
                                    self.streamed(run, seen)
                                    return
                                break  # interrupted: somebody will resume it
            self.follows["again"] += 1
            time.sleep(3)

    def streamed(self, run, seen):
        """A stream that ended had every event, once and in order."""
        for _ in range(60):
            with contextlib.suppress(Away):
                rows = query(f"SELECT part, seq FROM events WHERE run = {run} ORDER BY part, seq")
                for text in checks.streamed(seen, [f"{r['part']}.{r['seq']}" for r in rows]):
                    self.broken("live", f"run {run} over the API: {text}")
                self.follows["ended"] += 1
                return
            time.sleep(5)

    def free(self):
        """The first of two targets that no run has, or now and then of any two:
        a run has its hosts to itself, and one that finds them leased fails."""
        n = len(TARGETS)
        if self.dice.random() < 0.02:
            return self.dice.randrange(n)
        with self.lock:
            going = {int(r["params"].get("first", 0)) for r in self.runs.values() if not r.get("checked")}
        going |= {f for f, at in self.taken.items() if time.time() - at < 15}  # not seen in the database yet
        going.add(CLOCK_FIRST)
        left = [f for f in range(n) if not any((f - g) % n in (0, 1, n - 1) for g in going)]
        return self.dice.choice(left) if left else None

    def refused(self):
        """Somebody who may not run a voyage asks for it."""
        status, url, _ = self.viewer.ask(f"/voyages/{self.voyages['state']}/runs", {"mode": "apply", "p.name": "never", "p.first": 0})
        if status == 403:
            self.denied += 1
        elif status == 0 or status >= 500:
            self.unsure_denied += 1
        elif self.viewer.signed_in(url):
            self.broken("audit", f"a viewer ran a voyage: {status} {url}")

    def follow(self, who, run):
        """Follows a run live, and connects again when the connection is lost."""
        last, deadline = None, time.time() + 1800
        while time.time() < deadline and not self.halt.is_set():
            r = urllib.request.Request(f"{BASE}/runs/{run}/live", headers={"Last-Event-ID": last} if last else {})
            try:
                with who.web.open(r, timeout=60) as a:
                    for line in a:
                        if line.startswith(b"id: "):
                            new = line[4:].decode().strip()
                            if last and tuple(map(int, new.split("."))) <= tuple(map(int, last.split("."))):
                                self.broken("live", f"run {run}: event {new} after {last}")
                            last = new
                        elif line.startswith(b"event: end"):
                            self.follows["ended"] += 1
                            return
            except Exception:  # whatever cuts it, a browser connects again
                pass
            self.follows["again"] += 1
            time.sleep(2)

    def watch(self):
        """Follows the runs in the database: ended ones are checked, and those
        that wait for a person get one."""
        while not self.halt.is_set():
            try:
                rows = query(f"""SELECT r.id, r.voyage, r.mode, r.params, r.state, r.message, r.part, r.cancel, r.commit, r.run_id, extract(epoch FROM r.started_at) AS began,
                    extract(epoch FROM greatest(r.asked_at, r.started_at, r.ended_at, (SELECT max((e.event->>'ts')::timestamptz) FROM events e WHERE e.account = r.account AND e.run = r.id))) AS at
                    FROM runs r WHERE r.id > {self.before['run']} AND (r.state IN ('queued', 'running', 'interrupted') OR r.ended_at > now() - interval '10 minutes')""")
            except Away:
                time.sleep(3)
                continue
            for r in rows:
                with self.lock:
                    old = self.runs.get(r["id"], {})
                    new = self.runs[r["id"]] = old | r
                if new["state"] in OVER and not new.get("checked"):
                    self.check(new)
                elif new["state"] == "interrupted":
                    self.interrupted(new)
                elif new["state"] == "running" and not new["cancel"] and new["voyage"] != "broken" and self.dice.random() < 0.001:
                    self.dice.choice(self.people).ask(f"/runs/{new['id']}/cancel", {})
                    new["cancelled"] = True
            now = time.time()
            for text in checks.stuck([(r["id"], r["state"], r["at"]) for r in rows if r["state"] in ("queued", "running")], now):
                self.broken("stuck", re.sub(r" for \d+ s", "", text))
            if self.over.is_set() and not any(r["state"] in ("queued", "running", "interrupted") for r in rows) and all(
                    r.get("checked") for r in self.runs.values()):
                return
            time.sleep(4)

    def hosts(self, run):
        names, n = sorted(TARGETS), int(run["params"].get("first", 0))
        return [names[n % len(names)], names[(n + 1) % len(names)]]

    def lines(self, run, target):
        return sh(target, f"cat /srv/soak/{run['params']['name']} 2>/dev/null || true", timeout=20).splitlines()

    def interrupted(self, run):
        """Resumes a run as a person would: after a look at the hosts, when an
        operation was cut short."""
        since = run.setdefault("waits", time.time())
        # what is still under way on a target ends first
        if time.time() - since < STEPS[run["voyage"]][1] + 10:
            return
        form = {}
        if "not safe to repeat" in run["message"]:
            form = {"rerun": "yes"}
            try:
                seen = {t: self.lines(run, t) for t in self.hosts(run)}
            except Away:
                return
            for t, lines in seen.items():
                if lines:
                    self.reruns.setdefault(run["id"], {}).setdefault(t, []).append(int(lines[-1].split()[0]))
        status, _, _ = self.dice.choice(self.people).ask(f"/runs/{run['id']}/resume", form)
        if status == 200:
            run["resumed"] = run.get("resumed", 0) + 1
            run.pop("waits", None)
        elif form:  # it may have been taken, or not
            run["waits"] = time.time()

    def check(self, run):
        """The checks of a run that ended."""
        whole, applied = run["state"] == "succeeded", run["mode"] == "apply"
        steps = STEPS[run["voyage"]][0]
        try:
            for t in self.hosts(run) if applied and run["voyage"] != "broken" else []:
                if run["voyage"] == "state":
                    names = sh(t, f"ls /srv/soak/{run['params']['name']}.d 2>/dev/null || true", timeout=20).split()
                    found, kind = checks.ensured(names, steps, whole), "ensured"
                else:
                    again = self.reruns.get(run["id"], {}).get(t, [])
                    found, kind = checks.ledger(self.lines(run, t), steps, again, run["part"], whole), "ledger"
                for text in found:
                    self.broken(kind, f"run {run['id']} on {t}: {text}")
            rows = query(f"SELECT part, min(event->>'ts') AS low, max(event->>'ts') AS high FROM events WHERE run = {run['id']} GROUP BY part")
        except Away:
            return  # later
        for text in checks.events([(r["part"], 0, r[k]) for r in rows for k in ("low", "high")]):
            self.broken("events", f"run {run['id']}: {text}")
        if whole and applied and run["voyage"] != "broken" and run["part"] == 1:
            self.tabs(run, steps)
        if whole == (run["voyage"] == "broken" and applied) and not run.get("cancelled"):
            hit = any(w["kind"] == "target" and w["machine"] in self.hosts(run) and w["start"] <= run["at"] + 60 for w in self.faults)
            # refused says that the request was wrong, and the driver makes none that are
            if whole or run["state"] == "refused" or not (hit or self.leased(run)):
                self.broken("result", f"run {run['id']} of {run['voyage']} {run['state']}: {run['message'][-300:]}")
        run["checked"] = True
        self.ledgers += 1

    def tabs(self, run, steps):
        """What the page of a run shows of its commands and requests; now and
        then somebody opens the tabs of one of them."""
        with contextlib.suppress(Away):
            kinds = {r["type"]: r["n"] for r in query(f"SELECT event->>'type' AS type, count(*) AS n FROM events WHERE run = {run['id']} GROUP BY 1")}
            for text in checks.shown(kinds, steps, len(self.hosts(run))):
                self.broken("shown", f"run {run['id']}: {text}")
            if self.dice.random() > 0.1:
                return
            for op, tab, want in (("cmd.%", "commands", "/srv/soak"), ("http.get", "requests", "curl"), ("http.get", "responses", "")):
                rows = query(f"SELECT part, seq FROM events WHERE run = {run['id']} AND event->>'type' = 'op.end' AND event->'attrs'->>'op' LIKE '{op}' ORDER BY seq LIMIT 1")
                if not rows:
                    self.broken("shown", f"run {run['id']}: no end of an operation {op}")
                    continue
                status, url, body = self.viewer.ask(f"/runs/{run['id']}/{tab}/{rows[0]['part']}.{rows[0]['seq']}")
                if status == 200 and "/login" not in url:
                    self.opened += 1
                    if want not in body:
                        self.broken("shown", f"run {run['id']}: no {want!r} in its {tab}")
                elif status and status < 500 and status != 200:
                    self.broken("shown", f"run {run['id']}: its {tab} answer {status}")

    def leased(self, run):
        """Whether a run failed since another had its targets, as it must."""
        m = re.search(r"leased by run (\S+) of", run["message"])
        with self.lock:
            other = next((r for r in self.runs.values() if m and r["run_id"] == m[1]), None)
            near = [(r["began"], r["at"]) for r in self.runs.values() if r["id"] != run["id"] and {*self.hosts(run)} & {*self.hosts(r)}]
        if checks.taking(run["message"], run["began"] or 0, near):
            self.clashes += 1
            return True
        if not other or not {*self.hosts(run)} & {*self.hosts(other)} or other["state"] in OVER and other["at"] < run["began"]:
            return False
        self.clashes += 1
        return True

    def commits(self):
        """A new commit every half hour."""
        number = 0
        while not self.over.wait(1800 if self.minutes > 60 else 600):
            number += 1
            try:
                subprocess.run([f"{HERE}/serve.sh", "push", f"revision {number}"], check=True, capture_output=True, timeout=120, env=os.environ | {"REVISION": f"{int(self.start)}{number}"})
                self.approve(self.admin)
            except (Away, subprocess.SubprocessError, OSError) as e:
                self.log(f"a commit was not approved: {e}")

    # --- The faults -----------------------------------------------------------

    @contextlib.contextmanager
    def fault(self, name, kind, machine, **more):
        """A fault that begins now, and ends when its cause is gone."""
        f = {"name": name, "kind": kind, "machine": machine, "start": time.time(), "end": None, **more}
        with self.lock:
            self.faults.append(f)
        self.log(f"fault {name} on {machine} {more or ''}")
        try:
            yield f
        finally:
            f["end"] = time.time()
            self.log(f"fault {name} on {machine} is over after {f['end'] - f['start']:.0f} s")
            with open(f"{self.dir}/faults.jsonl", "a") as out:
                out.write(json.dumps(f) + "\n")

    def nap(self, low, high):
        time.sleep(self.dice.uniform(low, high))

    def spared(self):
        """One process of each role lives from the first hour to the fourth, so
        that a leak has the time to show."""
        return {"web2", "wk3"} if 3600 < time.time() - self.start < 4 * 3600 else set()

    def pick(self, machines, spare=True):
        free = [m for m in machines if m not in self.busy and not (spare and m in self.spared())]
        return self.dice.choice(free) if free else None

    def up(self, machine, unit=None):
        for _ in range(60):
            with contextlib.suppress(Away):
                if sh(machine, f"systemctl is-active {unit}" if unit else "true", timeout=10) is not None:
                    return
            time.sleep(2)
        raise Away(f"{machine} did not come back")

    def worker_killed(self, m):
        with self.fault("worker killed", "worker", m):
            sh(m, "systemctl kill --kill-whom=main -s KILL sidera-worker")
            self.up(m, "sidera-worker")

    def worker_gone(self, m):
        with self.fault("worker's machine gone", "worker", m):
            lxc("stop", "-f", m)
            self.nap(30, 120)
            lxc("start", m)
            self.up(m, "sidera-worker")

    def worker_stopped(self, m):
        with self.fault("worker stopped", "worker", m):
            sh(m, "systemctl stop sidera-worker", timeout=120)
            self.nap(10, 60)
            sh(m, "systemctl start sidera-worker")

    def worker_cut(self, m):
        with self.fault("worker cut off", "worker", m):
            rules = [f"{chain} {way} {a} -j DROP" for a in PGS.values() for chain, way in (("OUTPUT", "-d"), ("INPUT", "-s"))]
            try:
                sh(m, " && ".join(f"iptables -A {r}" for r in rules))
                self.nap(10, 180)
            finally:
                sh(m, "iptables -F")

    def whole(self):
        """Waits until all members of the cluster stream, or lead."""
        for _ in range(120):
            with contextlib.suppress(Away, ValueError, IndexError):
                members = json.loads(sh(leader(), "runuser -u postgres -- patronictl -c /etc/patroni/pg.yml list -f json", timeout=20))
                if len(members) == 3 and all(m["State"] in ("running", "streaming") for m in members):
                    return
            time.sleep(3)
        raise Away("the cluster of PostgreSQL is not whole after 6 minutes")

    def leader_killed(self, _):
        m = leader()
        with self.fault("leader killed", "db", m):
            lxc("stop", "-f", m)
            self.nap(30, 90)
            lxc("start", m)
            self.whole()

    def leader_stopped(self, _):
        m = leader()
        with self.fault("leader stopped", "db", m):
            sh(m, "systemctl stop patroni", timeout=120)
            self.nap(20, 60)
            sh(m, "systemctl start patroni", timeout=120)
            self.whole()

    def leader_moved(self, _):
        m = leader()
        with self.fault("leader moved", "db", m):
            sh(m, "runuser -u postgres -- patronictl -c /etc/patroni/pg.yml switchover --force", timeout=120)
            self.whole()

    def standby_killed(self, _):
        m = self.dice.choice([p for p in PGS if p != leader()])
        with self.fault("standby killed", "standby", m):
            lxc("restart", "-f", m)
            self.whole()

    def etcd_killed(self, _):
        m = self.dice.choice(list(PGS))
        with self.fault("etcd killed", "standby", m):
            sh(m, "systemctl kill --kill-whom=main -s KILL etcd")
            time.sleep(15)
            sh(m, "systemctl start etcd", timeout=120)
            self.whole()

    def web_killed(self, m):
        with self.fault("web killed", "web", m):
            sh(m, "systemctl kill --kill-whom=main -s KILL sidera-web")
            self.up(m, "sidera-web")

    def webs_killed(self, _):
        with self.fault("both webs killed", "web", "web1"):
            for m in WEBS:
                sh(m, "systemctl kill --kill-whom=main -s KILL sidera-web")
            for m in WEBS:
                self.up(m, "sidera-web")

    def balancer_restarted(self, m):
        with self.fault("load balancer restarted", "web", m):
            sh(m, "systemctl restart haproxy")

    def certificate_renewed(self, m):
        with self.fault("certificate renewed", "web", m):
            subprocess.run([f"{HERE}/serve.sh", "certificate"], check=True, capture_output=True, timeout=60)
            lxc("file", "push", "-q", "--mode", "0600", f"{HERE}/.state/pki/serve.pem", f"{m}/etc/haproxy/serve.pem")
            sh(m, "systemctl reload haproxy")

    def target_restarted(self, m):
        with self.fault("target restarted", "target", m):
            lxc("restart", "-f", m)
            time.sleep(10)

    def slow(self, _):
        with self.fault("slow network", "net", "web and workers"):
            on = [*WEBS, *WORKERS]
            try:
                for m in on:
                    with contextlib.suppress(Away):
                        sh(m, "tc qdisc add dev eth0 root netem delay 300ms loss 5%")
                time.sleep(120)
            finally:
                for m in on:
                    with contextlib.suppress(Away):
                        sh(m, "tc qdisc del dev eth0 root 2>/dev/null || true")

    def syslog_stuck(self, m):
        with self.fault("syslog stuck", "syslog", m):
            try:
                sh(m, "systemctl stop rsyslog syslog.socket; systemctl kill --kill-whom=main -s STOP systemd-journald")
                self.nap(30, 60)
            finally:
                sh(m, "systemctl kill --kill-whom=main -s CONT systemd-journald; systemctl start rsyslog")

    # name -> the machines that it may hit, and those that no other fault may have meanwhile
    def kinds(self):
        return {
            "worker_killed": WORKERS, "worker_gone": WORKERS, "worker_stopped": WORKERS, "worker_cut": WORKERS,
            "leader_killed": ["db"], "leader_stopped": ["db"], "leader_moved": ["db"], "standby_killed": ["db"], "etcd_killed": ["db"],
            "web_killed": WEBS, "webs_killed": ["webs"], "balancer_restarted": ["lb"], "certificate_renewed": ["lb"],
            "target_restarted": list(TARGETS), "slow": ["net"], "syslog_stuck": WEBS,
        }

    def inject(self, name, machine):
        try:
            getattr(self, name)(machine)
        except (Away, subprocess.SubprocessError) as e:
            self.log(f"the lab: {name} on {machine}: {e}")
            self.broken("lab", f"{name}: {e}")
        finally:
            with self.lock:
                self.busy.discard(machine)

    def chaos(self):
        kinds = self.kinds()
        todo = self.dice.sample(sorted(kinds), len(kinds)) if self.every else []
        self.over.wait(30)
        while not self.over.is_set():
            name = todo.pop(0) if todo else self.dice.choice(sorted(kinds))
            with self.lock:
                m = self.pick(kinds[name], spare=name not in ("worker_cut", "syslog_stuck"))
                if m == "webs" and self.spared():
                    m = None
                if m:
                    self.busy.add(m)
            if m:
                t = threading.Thread(target=self.inject, args=(name, m))
                t.start()
                if self.dice.random() < 0.5:
                    t.join()
            if self.every:
                self.over.wait(self.dice.uniform(20, 60))
            else:
                self.over.wait(self.dice.uniform(120, 360))
        for _ in range(100):  # the last faults end
            if not self.busy:
                return
            time.sleep(5)

    # --- What is measured -----------------------------------------------------

    def sample(self):
        """Measures the processes that live long. A run is a process of its own,
        with some seven connections: the sessions that the database counts for a
        machine follow the load, so they are noted and not judged."""
        for m, unit in [(w, "sidera-web") for w in WEBS] + [(w, "sidera-worker") for w in WORKERS]:
            with contextlib.suppress(Away, ValueError):
                pid, *values = map(int, sh(m, MEASURE % unit, timeout=10).split())
                for what, v in zip(checks.FLOORS, values, strict=True):
                    self.samples.setdefault(f"{m} {pid} {what}", []).append((time.time(), v))
        with contextlib.suppress(Away):
            for r in query("SELECT host(client_addr) AS a, count(*) AS n FROM pg_stat_activity WHERE datname = 'sidera' AND client_addr IS NOT NULL GROUP BY 1"):
                self.samples.setdefault(f"{r['a']} sessions", []).append((time.time(), r["n"]))

    def scan(self):
        """Looks for the values of the lab in logs and events."""
        for m in [*WEBS, *WORKERS, "lb"]:
            with contextlib.suppress(Away):
                text = sh(m, "journalctl -q --no-pager -o cat --since -70min; cat /var/log/auth.log /var/log/syslog 2>/dev/null | tail -n 200000", timeout=90)
                for found in checks.secrets(text, self.values):
                    self.broken("secrets", f"{m}: {found}")
        with contextlib.suppress(Away):
            text = json.dumps(query("SELECT event FROM events WHERE run > (SELECT max(id) - 60 FROM runs)"))
            for found in checks.secrets(text, self.values):
                self.broken("secrets", f"events: {found}")

    def windows_of(self, *kinds):
        with self.lock:
            return [(f["start"], f["end"]) for f in self.faults if f["kind"] in kinds]

    def judge(self):
        """The checks that look at all that there is."""
        for text in checks.answers(list(self.failures), self.windows_of("db", "web", "net")):
            self.broken("answers", text)
        for key, s in self.samples.items():
            what = key.split()[-1]
            if what not in checks.FLOORS:
                continue
            for text in checks.leak(s, floor=checks.FLOORS[what]):
                self.broken("leak", f"{key} {re.sub('[0-9]+$', '', text)}")

    def judge_audit(self):
        rows = query(f"SELECT result, count(*) AS n FROM audit WHERE id > {self.before['audit']} AND action IN ('apply', 'simulate') AND source NOT IN ('worker', 'schedule') GROUP BY 1")
        ids = [r["id"] for r in query(f"SELECT id FROM runs WHERE id > {self.before['run']} AND schedule = ''")]
        with self.lock:
            asked = dict(self.asked)
        names = query(f"SELECT id, params->>'name' AS name FROM runs WHERE id > {self.before['run']} AND schedule = ''")
        for text in checks.once([(r["id"], r["name"]) for r in names], asked):
            self.broken("once", text)
        for text in checks.audit({r["result"]: r["n"] for r in rows}, ids, self.accepted, self.unsure, self.denied, self.unsure_denied):
            self.broken("audit", text)
        entries = query(f"SELECT split_part(object, ' ', 2) AS name, extract(epoch FROM at) AS at, action <> 'leave out' AS ran FROM audit WHERE id > {self.before['audit']} AND source = 'schedule'")
        runs = query(f"SELECT count(*) AS n FROM runs WHERE id > {self.before['run']} AND schedule <> ''")[0]["n"]
        self.came = {"started": runs, "left_out": len(entries) - sum(e["ran"] for e in entries)}
        for text in checks.came([(e["name"], e["at"], e["ran"]) for e in entries], runs, self.turned["on"], self.turned["off"]):
            self.broken("schedule", text)

    def status(self, name="status.json"):
        with self.lock:
            states = {}
            for r in self.runs.values():
                states[r["state"]] = states.get(r["state"], 0) + 1
            hit = {}
            for f in self.faults:
                hit[f["name"]] = hit.get(f["name"], 0) + 1
            parts = [r["part"] for r in self.runs.values()]
            s = {
                "seed": self.seed, "minutes": round((time.time() - self.start) / 60, 1), "of": self.minutes, "runs": states, "checked": self.ledgers,
                "resumed_by_a_person": sum(r.get("resumed", 0) for r in self.runs.values()), "taken_over_or_resumed": sum(p > 1 for p in parts), "most_parts": max(parts, default=0),
                "steps_done_again_on_purpose": sum(len(v) for r in self.reruns.values() for v in r.values()),
                "faults": hit, "requests_failed": len(self.failures), "refused": self.denied, "leased_by_another": self.clashes, "followed": self.follows, "over_the_api": len(self.asked), "asked_twice": sum(len(g) > 1 for g in self.asked.values()), "tabs_opened": self.opened, "schedules": self.came, "told": self.told, "breaks": self.breaks,
                "last": {k: v[-1][1] for k, v in self.samples.items() if time.time() - v[-1][0] < 150},
            }
        with open(f"{self.dir}/{name}.new", "w") as f:
            json.dump(s, f, indent=1)
        os.replace(f"{self.dir}/{name}.new", f"{self.dir}/{name}")
        return s

    def run(self):
        if not all(m in lxc("list", "-f", "csv", "-c", "n").split() for m in [*PGS, *WEBS, *WORKERS, *TARGETS, "lb", "git"]):
            sys.exit(f"the lab is not whole in the project {PROJECT}: serve.sh up")
        self.prepare()
        self.log(f"{self.dir}: {self.minutes} minutes, seed {self.seed}")
        self.turn("on")
        signal.signal(signal.SIGTERM, lambda *_: self.over.set())
        signal.signal(signal.SIGINT, lambda *_: self.over.set())
        threads = [threading.Thread(target=self.guard, args=(f,), daemon=True) for f in (self.load, self.watch, self.commits, self.chaos)]
        for t in threads:
            t.start()
        scanned = time.time()
        while time.time() - self.start < self.minutes * 60 and not self.over.wait(60):
            self.sample()
            self.hurry()
            self.judge()
            if time.time() - scanned > 3600:
                scanned = time.time()
                self.scan()
            self.status()
        self.over.set()
        self.log("no new runs and no new faults: those that go on end")
        self.turn("off")
        deadline = time.time() + 1500
        for t in (threads[3], threads[0], threads[1]):
            t.join(max(deadline - time.time(), 1))
        if threads[1].is_alive() and not self.halt.is_set():
            left = {i: r["state"] for i, r in self.runs.items() if not r.get("checked")}
            self.broken("stuck", f"runs that did not end after the load: {left}")
        for t in self.asking:
            t.join(max(deadline - time.time(), 1))
        self.scan()
        self.judge()
        for _ in range(20):
            try:
                self.judge_audit()
                self.judge_told()
                break
            except Away:
                time.sleep(5)
        s = self.status("report.json")
        self.log("report: " + json.dumps({k: v for k, v in s.items() if k != "last"}))
        return 1 if s["breaks"] else 0

    def guard(self, f):
        """A thread of the driver that fails is a failure of the lab, and stops it."""
        try:
            f()
        except Exception as e:
            import traceback
            self.log(traceback.format_exc())
            self.broken("driver", f"{f.__name__}: {e!r}")
            self.over.set()


if __name__ == "__main__":
    a = argparse.ArgumentParser(description=__doc__)
    a.add_argument("--minutes", type=float, default=480)
    a.add_argument("--seed", type=int, default=int(time.time()))
    a.add_argument("--every-fault", action="store_true", help="each fault once, one after the other, before those at random")
    o = a.parse_args()
    sys.exit(Soak(o.minutes, o.seed, o.every_fault).run())
