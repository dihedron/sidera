"""The names that every module has, without loading anything.

This file is documentation: nothing runs it. sidera reads it for the Manual
and for editors, and a test keeps it in step with the program.
"""

def approve(message, timeout = "24h", second_person = False):
    """Stops the course until a person says yes.

    Only the entry function, or one that it calls, can ask, and only while
    nothing else goes on: not in parallel(), serial() or spawn(), and with every
    future joined.

    On a terminal, sidera asks there. In sidera serve the run ends and has the
    state waiting, until somebody with the role approver answers on its page.
    Elsewhere the run ends too, if it has a state store, and goes on with
    sidera course resume RUN_ID --approve, or --refuse. While nobody has
    answered, a run that ended holds no lease: what the course read before the
    question may have changed since.

    A simulation does not ask, and the answer is unknown there. In a test the
    answer is yes, by "test", unless mock.op("approve", ...) sets another.

    Args:
      message (string): what the person is asked, up to 1000 characters. Say what
        was done and what comes next.
      timeout (duration): how long to wait, from "1m" to "720h", which is 30 days.
      second_person (bool): whether the answer must come from another person than
        the one who asked for the run. Only sidera serve can tell, and with True
        the call fails elsewhere.

    Returns:
      approval: who approved, and what they wrote.

    Fails:
      With the kind approval_refused when the answer is no, with the name and the
      comment in the message; with approval_timeout when nobody answered in time.
      attempt() catches both.

    Example:
      parallel(ctx.fleet.group("web-first"), upgrade)
      ok = approve("web-first is upgraded. Upgrade the others?", timeout = "4h")
      log.info("approved", by = ok.by, comment = ok.comment)
    """

def assert_(cond, msg = "assertion failed"):
    """Fails the task unless a condition holds.

    Use it for what the course takes for granted, such as an odd number of
    members. The name ends with an underscore because the test files have a
    module named assert.

    Args:
      cond (any): what must hold; None, False, 0 and what is empty do not.
      msg (string): the text of the error.

    Fails:
      With the kind fail, when cond does not hold.

    Example:
      assert_(len(members) % 2 == 1, "etcd needs an odd number of members")
    """

def attempt(fn, *args, **kwargs):
    """Calls a function, and gives its error back as a value.

    Without it, an error ends the task. It catches the errors of operations and
    those of fail(). An exhausted step budget and a run that is stopping are not
    caught.

    What the function had done before the error stays done.

    Args:
      fn (function): what to call, a function of the course or an operation,
        given by position.
      *args (any): its arguments by position, such as the host.
      **kwargs (any): its arguments by name.

    Returns:
      outcome: ok, with the value that fn returned, or the error.

    Example:
      o = attempt(cmd.query, h, script = "test -f /etc/app.conf")
      if not o.ok and o.error.kind == "exit_code":
          log.info("not configured yet", host = h.name)
    """

def fail(msg):
    """Ends the task with an error.

    In a fan-out only this host fails; whether the others go on is for max_fail
    to say.

    Args:
      msg (string): what is wrong, and what the reader can do about it, given by
        position.

    Fails:
      Always, with the kind fail.

    Example:
      fail("%s has no variable http_port: set it in the fleet" % h.name)
    """

def host(name, address = "", port = 22, user = "", become = "", groups = [], vars = {}, host_key = None, jump = "", password = None, become_password = None, ssh_key = None):
    """Makes a host that is not in the fleet, such as a machine the course just made.

    The host is not added to ctx.fleet: the course passes it on, alone or in a
    hostset(). Nothing connects to it yet; wait_for() waits until it answers.

    In a simulation the address may not be known yet. The host is made all the
    same, and operations on it are reported and not run.

    Args:
      name (string): the name in the messages; no host of the fleet has it.
      address (string): the name or IP address to connect to; the name of the
        host if it is empty.
      port (int): the port of SSH.
      user (string): who logs in; if empty, ssh.user of sidera.yaml, or else
        the user who runs sidera.
      become (string): "sudo" or "doas", for operations with _become.
      groups (list[string]): the names of its groups, for h.groups. It does
        not join the groups of the fleet.
      vars (map[string, any]): its variables, for h.vars.
      host_key (optional[string]): its public keys, one on a line as in a .pub
        file. Only these are accepted then.
      jump (any): the host to go through: a host, or the name of one in the
        fleet.
      password (optional[secret]): the password to log in with, as secret().
      become_password (optional[secret]): the password that sudo asks for, as
        secret().
      ssh_key (optional[secret]): the private key to log in with, as secret(),
        instead of the keys of whoever runs sidera. It is read when sidera first
        connects, so the course may make it before.

    Returns:
      host: the host.

    Fails:
      When the fleet has a host with this name, when jump is not known, and
      while a module loads: call it in a function.

    Example:
      new = host("web-03", address = "192.0.2.13", user = "deploy", become = "sudo")
      wait_for(new)
    """

def hostset(hosts = []):
    """Makes a set of hosts.

    The set keeps the order in which the hosts were made, those of the fleet
    first, and has each host once.

    Args:
      hosts (list[host]): the hosts, or any sequence of hosts, given by position.

    Returns:
      hostset: the set, which combines with others: web | hostset([new]).

    Example:
      parallel(ctx.fleet.group("web") | hostset([new]), deploy)
    """

def is_known(v):
    """Tells whether a value is known already.

    In a simulation, what only a change can tell is unknown, such as the address
    of a machine that does not exist yet. Ask before a decision is made on such
    a value: an unknown one in an if stops the simulation.

    Args:
      v (any): the value, given by position. A list, a dict or a record is known
        when all that is in it is known.

    Returns:
      bool: False if v is unknown or holds something unknown. Always True when
        the course is applied.

    Example:
      if is_known(vm.out.ipv4) and vm.out.ipv4.startswith("192.0.2."):
          log.info("in the lab", address = vm.out.ipv4)
    """

def join(futures, max_fail = 0):
    """Waits for the work that spawn() started, and returns its results.

    It waits for all of it, whether some fails or not. The function that called
    spawn() must be the one that joins.

    Args:
      futures (list[future]): what spawn() returned.
      max_fail (any): how many may fail: a number, or a percentage such as
        "10%".

    Returns:
      list[any]: what each function returned, in the order of futures. For one
        that failed within max_fail, its outcome.

    Fails:
      With the kind max_fail, when more failed. Only after all have ended.

    Example:
      db_f = spawn(make_db, "prod")
      web_f = spawn(make_web, "prod", count = 3)
      db, web = join([db_f, web_f])
    """

def parallel(hosts, body, limit = 0, max_fail = 0, fail_fast = False):
    """Runs a function on every host at once.

    Each host has a task of its own. The tasks share nothing that can change:
    what a task finds out, it returns. A host that fails does not stop the
    others, unless fail_fast is set.

    Use serial() when some hosts must keep working while others change.

    Args:
      hosts (hostset): where to run; a single host will do too.
      body (function): takes the host. What it returns is the value of the host.
      limit (int): how many hosts run at a time; 0 for all of them. The setting
        --forks limits the operations of the whole run in any case.
      max_fail (any): how many hosts may fail: a number, or a percentage such
        as "10%", rounded down.
      fail_fast (bool): once too many failed, start no more hosts, and stop the
        others after the operation they are running.

    Returns:
      perhost: the outcome of each host, in the order of hosts.

    Fails:
      With the kind max_fail, when more hosts failed. Only after the tasks that
      were running have ended; what they changed stays.

    Example:
      def install(h):
          return pkg.package(h, name = "nginx", _become = True)

      res = parallel(ctx.fleet.group("web"), install, max_fail = "10%")
      changed = res.changed()
    """

def params(**declarations):
    """Declares the parameters of a course.

    Assign it to PARAMS at the top level of the file of the course. The values
    come from -p name=value on the command line, and the course finds them in
    ctx.params, checked.

    Args:
      **declarations (any): the parameters by name, each made with param.TYPE().

    Returns:
      any: the declarations, for PARAMS only.

    Example:
      PARAMS = params(
          env = param.string(enum = ["staging", "prod"], default = "staging", doc = "where to deploy"),
          replicas = param.int(default = 2, doc = "web servers on each site"),
      )
    """

def provides(packages = [], tools = []):
    """Says what a module installs, for the argument provides of tools().

    Args:
      packages (list[string]): the names that pkg.package may install. A name
        may end with "*"; "*" alone is for a module that installs what its
        parameters name.
      tools (list[string]): the commands that come with them, which the module
        may then run.

    Returns:
      any: the declaration, for tools() only.

    Example:
      TOOLS = tools(provides = provides(packages = ["patroni"], tools = ["patronictl"]))
    """

def record(name, **fields):
    """Makes a type of record, with typed fields.

    The type is a function: called with all the fields by name, it makes a
    record, and an unknown field, one that is missing or a value of the wrong
    type is an error at once. A record cannot change. Use struct() when the
    types need no check.

    Args:
      name (string): the name of the type, in messages, given by position.
      **fields (any): the type of each field: a text such as "string", "int" or
        "list[string]", or another type of record.

    Returns:
      function: the type.

    Example:
      Member = record("Member", name = "string", port = "int", tags = "list[string]")
      m = Member(name = "db1", port = 5432, tags = [])
    """

def requires(sidera = "", plugins = {}, modules = {}):
    """Says which versions a module works with.

    Assign it to REQUIRES at the top level, with literals only: sidera reads it
    without running the module, and compares it before a run starts.

    A range is two versions with brackets: "[" and "]" include the version next
    to them, "(" and ")" do not, and an end may be empty: "[0.6.0,)" is 0.6.0
    and later.

    Args:
      sidera (string): the range of versions of sidera.
      plugins (map[string, string]): the range of each plugin whose operations
        the file loads.
      modules (map[string, string]): the range of each repository that the file
        loads modules from.

    Returns:
      any: the declaration, for REQUIRES only.

    Example:
      REQUIRES = requires(sidera = "[0.17.0,)", plugins = {"lxd": "[0.7.0,)"})
    """

def retry(fn, attempts = 3, delay = "1s", backoff = 1.0):
    """Calls a function until it succeeds.

    It is for what fails for a moment, such as a service that has just started.
    The function runs again from its beginning, so it must be safe to repeat.
    For a host that is starting, use wait_for().

    Args:
      fn (function): what to call, without arguments: use a lambda to give it
        some.
      attempts (int): how many times at most, from 1 to 100.
      delay (duration): the wait after the first failure.
      backoff (float): what the wait is multiplied by after each failure, from
        1 to 10. A wait is an hour at most.

    Returns:
      any: what fn returned.

    Fails:
      When the last attempt fails, with its error.

    Example:
      retry(lambda: http.get(url = "http://192.0.2.11/health"), attempts = 10, delay = "2s")
    """

def secret(ref):
    """Refers to a secret, which is read only when an operation needs it.

    The value never shows: it prints as <secret>, and cannot be compared, joined
    to a text or matched. Give it to an argument of the type secret, or to
    template.render() and yaml.encode(), whose result is then a secret too.

    Args:
      ref (string): where the secret is: "env:NAME" for a variable of the
        environment, "file:PATH" for a file, "identity:AUDIENCE" for a token that
        proves to the service AUDIENCE who runs sidera, or the scheme of a
        plugin, such as "vault:kv/db#password". It is given by position.

    Returns:
      secret: the reference.

    Fails:
      When ref is malformed. One that does not exist fails later, in the
      operation that needs it.

    Example:
      file.content(h, path = "/etc/app/token", secret_data = secret("env:APP_TOKEN"), mode = "0600", _become = True)
    """

def serial(hosts, body, batch = None, max_fail = 0, pause = None):
    """Runs a function on the hosts in batches, one batch after another.

    The hosts of a batch run at once; the next batch starts when all of them
    have ended. When too many have failed, no other batch starts, so a bad
    update stops at the first hosts.

    Args:
      hosts (hostset): where to run; a single host will do too.
      body (function): takes the host. What it returns is the value of the host.
      batch (any): how many hosts in a batch: a number, a percentage such as
        "25%", or a list of them, such as [1, "25%"], whose last one repeats.
        None puts all the hosts in one batch.
      max_fail (any): how many hosts may fail, in each batch and in all: a
        number, or a percentage such as "10%", rounded down.
      pause (duration): the wait between two batches.

    Returns:
      perhost: the outcome of each host, in the order of hosts.

    Fails:
      With the kind max_fail, when more hosts failed. The hosts of the batches
      that did not start are skipped.

    Example:
      serial(ctx.fleet.group("web"), lambda h: service.restart(h, name = "nginx", _become = True), batch = 1, pause = "10s")
    """

def spawn(fn, *args, **kwargs):
    """Starts a function next to the one that calls, and goes on.

    Use it for different work at the same time; for the same work on many hosts,
    use parallel(). The function that spawns must also join(): sidera refuses a
    course that does not.

    Args:
      fn (function): what to run, given by position.
      *args (any): its arguments by position. They can no longer change.
      **kwargs (any): its arguments by name.

    Returns:
      future: what join() takes.

    Example:
      f = spawn(make_db, "prod")
      make_web("prod")
      db = join([f])[0]
    """

def struct(**fields):
    """Makes a value with fields.

    The fields are read as s.name, and cannot be set again. Use record() to have
    the types checked.

    Args:
      **fields (any): the fields.

    Returns:
      struct: the value.

    Example:
      paths = struct(conf = "/etc/app", data = "/var/lib/app")
      log.info(paths.conf)
    """

def tools(required = [], optional = [], provides = None):
    """Says which commands the scripts of a module run on a host.

    Assign it to TOOLS at the top level, with literals only. Commands that every
    host has, such as cat and sed, are not declared; nor are sudo and doas,
    which _become uses. A script that runs a command that is not declared is
    refused before the run.

    Args:
      required (list[string]): the commands that a host must have. They are
        looked for before the first operation of the module on each host.
      optional (list[string]): those that are used when a host has them:
        facts.tools tells.
      provides (any): what the module installs, made with provides().

    Returns:
      any: the declaration, for TOOLS only.

    Example:
      TOOLS = tools(
          required = ["systemctl"],
          optional = ["jq"],
          provides = provides(packages = ["postgresql-*"], tools = ["psql"]),
      )
    """

def wait_for(host, condition = "ssh", timeout = "5m", port = 0, path = "", regex = ""):
    """Waits until a host is ready.

    It asks again and again, and changes nothing. In a simulation it does not
    wait for a host whose address is not known yet, and in a test it returns at
    once.

    Args:
      host (host): the host.
      condition (enum{ssh,login,port,path,regex}): what to wait for. ssh: it can be
        logged in to, and runs a script; a connection that is open will do. login:
        a new connection can log in, beside the one that is open; use it after a
        change of the firewall or of sshd, which an open one survives. port:
        something on it listens on port. path: path exists. regex: the file path
        has a match for regex.
      timeout (duration): how long to wait at most.
      port (int): for the condition port.
      path (path): for the conditions path and regex.
      regex (string): for the condition regex: an expression as those of re, in
        which ^ and $ match at each line. Only the last MiB of the file is read.

    Fails:
      When the time is over: with the kind unreachable if the host never
      answered, or timeout if it did and the condition did not hold. At once,
      when waiting cannot help, such as for a wrong host key.

    Example:
      wait_for(new, timeout = "2m")
      wait_for(new, condition = "regex", path = "/var/log/cloud-init.log", regex = "finished at")
    """
