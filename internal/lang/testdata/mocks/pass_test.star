load("@op//t", "t")
load("@op//a", "a")
load("//lib.star", "deploy")

def test_returns(ctx):
    mock.op("t.pkg", returns = {"version": "1.2"}, changed = True)
    mock.op("t.restart")
    assert.eq(deploy(ctx, [host("w1"), host("w2")]), "1.2")
    assert.eq(len(mock.calls("t.pkg")), 2)
    c = mock.calls("t.restart")[0]
    assert.eq(c.host, "w1")
    assert.eq(mock.calls("t.pkg")[0].args, {"name": "nginx", "state": "present"})
    assert.eq(c.options["_become"], None)
    assert.eq(ctx.mode, "test")
    assert.eq(ctx.now, "2000-01-01T00:00:00Z")

def test_zero_values(ctx):
    mock.op("t.pkg")
    deploy(ctx, [host("w1")])
    assert.eq(mock.calls("t.restart"), [])
    r = t.pkg(host("w1"), name = "x").out
    assert.eq([r.version, r.n, r.ok, r.f, r.b, r.l, r.m, r.o, r.e, r.r.a], ["", 0, False, 0.0, b"", [], {}, None, "x", ""])
    assert.ne(r.d, "")
    assert.true(r.s != None)
    assert.contains([1, 2], 2)

def test_answer(ctx):
    mock.op("t.pkg", answer = lambda c: {"returns": {"version": c.host}, "changed": c.host == "w2", "diff": "d", "message": ""})
    mock.op("t.restart")
    assert.eq(deploy(ctx, [host("w1"), host("w2")]), "w2")
    assert.eq(len(mock.calls("t.restart")), 1)

def test_fails(ctx):
    mock.op("t.pkg", fails = "precondition", message = "no repository")
    assert.fails(lambda: deploy(ctx, [host("w1")]), "no repository")
    r = attempt(t.pkg, host("w1"), name = "x")
    assert.eq([r.ok, r.error.kind], [False, "precondition"])

def test_answer_fails(ctx):
    mock.op("t.pkg", answer = lambda c: {"fails": "unreachable"})
    assert.fails(lambda: t.pkg(host("w1"), name = "x"))

def test_last_mock_wins(ctx):
    mock.op("t.loc")
    mock.op("t.loc", fails = "x")
    assert.fails(lambda: t.loc())

def test_endpoints(ctx):
    mock.op("a.get")
    a.get(a.connect(), _name = "n")
    mock.op("a.connect", fails = "denied", message = "no")
    assert.fails(lambda: a.get(a.connect()), "endpoint a: no")
    assert.eq(mock.calls("a.get")[0].endpoint, "a")

def test_answers_one_at_a_time(ctx):
    seen = {"calls": 0}

    def answer(c):
        seen["calls"] += 1
        return {"changed": True}

    def many(h):
        for _ in range(200):
            t.restart(h)

    mock.op("t.restart", answer = answer)
    join([spawn(many, host("w%d" % i)) for i in range(8)])
    assert.eq(seen["calls"], 1600)

def test_an_answer_that_calls(ctx):
    mock.op("t.restart", answer = lambda c: {"changed": True})
    mock.op("t.pkg", answer = lambda c: {"changed": t.restart(host("w1")).changed})
    assert.true(t.pkg(host("w1"), name = "x").changed)

def test_approve(ctx):
    assert.eq(approve("go on?", timeout = "5m").by, "test")
    mock.op("approve", returns = {"by": "ann", "comment": "fine"})
    r = approve("and now?")
    assert.eq([r.by, r.comment], ["ann", "fine"])
    mock.op("approve", fails = "approval_refused", message = "not today")
    o = attempt(approve, "really?")
    assert.eq([o.error.kind, o.error.message], ["approval_refused", "not today"])
    assert.eq([c.args["message"] for c in mock.calls("approve")], ["go on?", "and now?", "really?"])
    assert.eq(mock.calls("approve")[0].args["timeout"], "5m0s")
