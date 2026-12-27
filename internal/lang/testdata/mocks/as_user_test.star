load("@op//t", "t")
load("@op//a", "a")

def users(name = "t.restart"):
    return [c.options["_become"] for c in mock.calls(name)]

def test_host(ctx):
    mock.op("t.restart")
    h = host("w1")
    root = h.as_user("root")
    t.restart(root)
    t.restart(root, _become = False)
    t.restart(root, _become = "app")
    t.restart(root.as_user("db"))
    t.restart(h)
    assert.eq(users(), ["root", None, "app", "db", None])
    assert.eq(root.name, "w1")
    assert.eq(str(root), 'host("w1").as_user("root")')

def test_required(ctx):
    mock.op("t.root")
    h = host("w1")
    t.root(h)
    t.root(h.as_user("app"))
    assert.eq(users("t.root"), ["root", "app"])

def test_equality(ctx):
    h = host("w1")
    assert.true(h.as_user("root") == h.as_user("root"))
    assert.true(h.as_user("root") != h)
    assert.true(h.as_user("root") != h.as_user("app"))
    assert.eq(len({h: 1, h.as_user("root"): 2}), 2)

def test_sets(ctx):
    mock.op("t.restart")
    web = hostset([host("w1"), host("w2")])
    root = web.as_user("root")
    r = parallel(root, lambda h: t.restart(h))
    assert.eq(users(), ["root", "root"])
    # results are per host, whoever asks
    assert.true(r[web[0]].ok)
    assert.true(web[0] in root)
    assert.eq(r.ok().names(), ["w1", "w2"])
    assert.eq(r.ok()[0], root[0])
    # the left set says as whom
    assert.eq([h for h in root | web], [h for h in root])
    assert.eq([h for h in web & root], [h for h in web])
    assert.eq([h for h in hostset([root[0], web[0]])], [root[0]])
    assert.eq(root.filter(lambda h: h.name == "w2")[0], root[1])

def test_refuses(ctx):
    assert.fails(lambda: host("w1").as_user(""), "as_user: want a user name")
    assert.fails(lambda: host("w1").as_user("a b"), "as_user: want a user name")
    assert.fails(lambda: host("w1").as_user(True), "as_user")
