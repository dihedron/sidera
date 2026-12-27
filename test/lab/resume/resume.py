#!/usr/bin/env python3
"""Cuts runs short at random and resumes them, for hours: SIGKILL, SIGINT and
SIGTERM to sidera, and a PostgreSQL that stops, crashes or does not answer.

  resume.py --sidera BIN --fleet fleet.star --identity KEY --hours 8

After each run it looks at the hosts. Every command must have run, and run
again only if resume said that it was in flight; no temporary directory and no
lease may be left. The course is main.star. PostgreSQL runs in a container of
its own, whose name begins with sidera-resume; --state names another database,
whose faults are then the command --fault. See .specs/sidera-durability.md §7.
"""
import argparse, base64, json, os, random, re, shlex, shutil, signal, subprocess, sys, tempfile, threading, time

HERE = os.path.dirname(os.path.abspath(__file__))
JOURNAL = "/tmp/sidera-resume"
IMAGE = "postgres:17-alpine"


class Database:
    """A PostgreSQL in a container, reached through its socket."""

    def __init__(self):
        self.dir = tempfile.mkdtemp(prefix="sidera-resume")  # a socket's path is short
        os.chmod(self.dir, 0o777)  # the container's user makes the socket
        self.name = os.path.basename(self.dir)
        self.url = "postgres://postgres@/postgres?host=" + self.dir
        docker("run", "-d", "--name", self.name, "--network", "none", "-e", "POSTGRES_HOST_AUTH_METHOD=trust",
               "-v", self.dir + ":/var/run/postgresql", IMAGE)
        self.wait()

    def wait(self):
        for _ in range(300):
            # the image restarts the server once: wait for the container's first process
            if docker("exec", self.name, "sh", "-c", '[ "$(cat /proc/1/comm)" = postgres ] && pg_isready -qU postgres', check=False) == 0:
                return
            time.sleep(0.2)
        sys.exit("PostgreSQL does not answer")

    def fault(self, rng):
        kind = rng.choice(["restart", "crash", "pause", "long pause"])
        if kind == "restart":
            docker("restart", "-t", "20", self.name)
        elif kind == "crash":
            docker("kill", self.name)
            time.sleep(rng.uniform(0, 5))
            docker("start", self.name)
        else:
            docker("pause", self.name)
            time.sleep(rng.uniform(1, 8) if kind == "pause" else 75)  # sidera waits for a minute
            docker("unpause", self.name)
        self.wait()
        return kind

    def close(self):
        docker("rm", "-f", "-v", self.name, check=False)
        # the image makes the directory its own
        docker("run", "--rm", "--network", "none", "-v", self.dir + ":/d", "--entrypoint", "chown", IMAGE, "-R", str(os.getuid()), "/d", check=False)
        shutil.rmtree(self.dir, ignore_errors=True)


class Given:
    """A database of the operator, with a command that harms it."""

    def __init__(self, url, command):
        self.url, self.command = url, command

    def fault(self, _):
        return "fault rc %d" % subprocess.run(self.command, shell=True, stdout=subprocess.DEVNULL).returncode

    def close(self):
        pass


def docker(*args, check=True):
    return subprocess.run(["docker", *args], stdout=subprocess.DEVNULL, stderr=None if check else subprocess.DEVNULL, check=check).returncode


class Lab:
    def __init__(self, o, work):
        self.o, self.work = o, work
        for name in ("main.star", "sidera.lock"):
            shutil.copy(os.path.join(HERE, name), work)
        shutil.copy(o.fleet, os.path.join(work, "fleet.star"))
        with open(o.fleet) as f:
            self.hosts = re.findall(r'^host\("([^"]+)", address = "([^"]+)", user = "([^"]+)".*host_key = "([^"]+)"', f.read(), re.M)
        if not self.hosts:
            sys.exit("no host in " + o.fleet)
        self.known = os.path.join(work, "known_hosts")
        with open(self.known, "w") as f:
            f.writelines("%s %s\n" % (address, key) for _, address, _, key in self.hosts)
        self.key = os.path.join(work, "state.key")
        with open(os.open(self.key, os.O_CREAT | os.O_WRONLY, 0o600), "w") as f:
            f.write(base64.b64encode(os.urandom(32)).decode())

    def configure(self, url):
        with open(os.path.join(self.work, "sidera.yaml"), "w") as f:
            f.write("ssh: {identities: [%s]}\nstate:\n  url: '%s'\n  key: 'file:%s'\n  keep: 1h\n" % (self.o.identity, url, self.key))
            if self.o.password:
                f.write("  password: env:%s\n" % self.o.password)

    def ssh(self, host, command):
        _, address, user, _ = host
        r = subprocess.run(["ssh", "-n", "-i", self.o.identity, "-o", "UserKnownHostsFile=" + self.known, "-o", "BatchMode=yes",
                            "-o", "ConnectTimeout=20", user + "@" + address, command], capture_output=True, text=True)
        if r.returncode:
            raise RuntimeError("%s: %s" % (host[0], r.stderr.strip()))
        return r.stdout

    def course(self, args, cut, rng, database):
        """Runs sidera, and cuts it short after cut seconds, if that is not None."""
        p = subprocess.Popen([self.o.sidera, "course", *args, "-o", "json"], cwd=self.work, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                             text=True, start_new_session=True)
        how = None
        try:
            out, err = p.communicate(timeout=300 if cut is None else cut)
        except subprocess.TimeoutExpired:
            if cut is None:
                p.kill()
                p.communicate()
                return {"rc": "hang", "how": "none", "err": "", "out": ""}
            if rng.random() < self.o.database:
                said = []
                t = threading.Thread(target=lambda: said.append(database.fault(rng)))
                t.start()
            else:
                t, said = None, [rng.choice(["SIGKILL", "SIGINT", "SIGTERM"])]
                p.send_signal(getattr(signal, said[0]))
            try:
                out, err = p.communicate(timeout=300)
            except subprocess.TimeoutExpired:
                p.kill()
                p.communicate()
                return {"rc": "hang", "how": "after a fault", "err": "", "out": ""}
            finally:
                if t:
                    t.join()
            how = said[0] if said else "a fault that failed"
        return {"rc": p.returncode, "how": how, "err": err, "out": out}


def iteration(lab, database, rng, steps):
    for h in lab.hosts:
        lab.ssh(h, "rm -f %s %s-aside" % (JOURNAL, JOURNAL))
    whole = lab.o.seconds
    r = lab.course(["apply", "main.star", "-p", "steps=%d" % steps], rng.uniform(0.05, whole), rng, database)
    said = re.search(r'"run_id":"([^"]+)"', r["out"])
    history, allowed, cuts = [[r["rc"], r["how"]]], {}, 1
    log = {"run": said and said[1], "history": history, "problems": []}
    bad = log["problems"].append
    leases = False
    while r["rc"] != 0:
        if r["rc"] == "hang" or len(history) > 60:
            bad("it hangs, or never ends")
            return log
        if r["how"] is None:  # nothing cut it short
            bad("rc %s: %s" % (r["rc"], r["err"][-800:]))
            return log
        if not said:
            log["never started"] = True  # cut before the first event
            return log
        cut = rng.uniform(0.05, whole) if cuts < 5 else None
        cuts += 1
        r = lab.course(["resume", said[1]], cut, rng, database)
        history.append([r["rc"], r["how"]])
        if "the run ended: there is nothing to resume" in r["err"]:
            # killed after its last word: only its leases are left, until they expire
            history.append("ended")
            leases = True
            break
        flight = re.findall(r"^  (\S+) on (\S+), called at", r["err"], re.M)
        if r["rc"] == 3 and "not safe to repeat" in r["err"]:
            for op, host in flight:
                allowed[host] = allowed.get(host, 0) + 1
            r = lab.course(["resume", said[1], "--rerun-inflight"], cut, rng, database)
            history.append([r["rc"], r["how"], "again: %d" % len(flight)])
        elif r["rc"] == 3 and "no such run in the database" in r["err"]:
            log["never started"] = True
            return log
    log["allowed"] = allowed
    want = "".join(str(i) for i in range(steps)) + "s"
    for h in lab.hosts:
        seen, aside, *left = lab.ssh(h, "tr -d '\\n' <%s; echo; tr -d '\\n' <%s-aside; echo; ls -A /tmp" % (JOURNAL, JOURNAL)).split("\n")
        extra = len(seen) - len(want) + len(aside) - 1
        if re.sub(r"(.)\1+", r"\1", seen) != want or set(aside) != {"a"} or extra > allowed.get(h[0], 0):
            bad("%s: journal %s, aside %s, %d in flight" % (h[0], seen, aside, allowed.get(h[0], 0)))
        if leases:
            lab.ssh(h, "rm -rf /tmp/.sidera-lease")
            left = [x for x in left if x != ".sidera-lease"]
        left = [x for x in left if x.startswith((".sr.", ".sidera-lease"))]
        if left:
            bad("%s: left behind: %s" % (h[0], left))
            # or every later run would find them again
            lab.ssh(h, "cd /tmp && rm -rf -- " + " ".join(map(shlex.quote, left)))
    end = [json.loads(x) for x in r["out"].splitlines() if '"run.end"' in x]
    value = end and json.dumps(end[-1])
    if leases:
        return log
    if not value or value.count("exit_code") < 1 or value.count(str(steps - 1)) < len(lab.hosts):
        bad("the value of the course: %s" % value)
    return log


def main():
    a = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    a.add_argument("--sidera", required=True, type=os.path.abspath)
    a.add_argument("--fleet", required=True, help="a fleet file whose hosts have address, user and host_key, in this order")
    a.add_argument("--identity", required=True, type=os.path.abspath, help="the SSH key")
    a.add_argument("--hours", type=float, default=8)
    a.add_argument("--seed", type=int, default=int(time.time()))
    a.add_argument("--seconds", type=float, default=4, help="how long a whole run takes, about")
    a.add_argument("--database", type=float, default=0.3, help="the share of the faults that hit the database")
    a.add_argument("--state", help="state.url of a database of yours")
    a.add_argument("--password", help="with --state: the variable that holds the password")
    a.add_argument("--fault", default="false", help="with --state: the command that harms it, and returns when it is whole again")
    a.add_argument("--out", default="resume.jsonl", type=os.path.abspath)
    a.add_argument("--stop", type=int, default=3, help="give up after so many bad runs")
    o = a.parse_args()
    rng = random.Random(o.seed)
    work = tempfile.mkdtemp(prefix="sidera-resume-project")
    lab = Lab(o, work)
    database = Given(o.state, o.fault) if o.state else Database()
    runs = cuts = bad = lost = 0
    end = time.time() + o.hours * 3600
    try:
        lab.configure(database.url)
        with open(o.out, "a") as out:
            while time.time() < end and bad < o.stop:
                runs += 1
                try:
                    log = iteration(lab, database, rng, rng.randint(2, 9))
                except RuntimeError as e:  # the lab, not sidera
                    log = {"history": [], "problems": [], "lab": str(e)}
                    lost += 1
                    time.sleep(10)
                cuts += sum(1 for h in log["history"] if h != "ended" and h[1])
                bad += bool(log["problems"])
                out.write(json.dumps({"n": runs, "seed": o.seed, "at": int(time.time()), **log}) + "\n")
                out.flush()
    finally:
        database.close()
        print("runs %d, cut short %d times, bad %d, lab failures %d; seed %d; %s" % (runs, cuts, bad, lost, o.seed, o.out))
        if not bad:
            shutil.rmtree(work, ignore_errors=True)
        else:
            print("the project and its logbook: " + work)
    sys.exit(bool(bad))


if __name__ == "__main__":
    main()
