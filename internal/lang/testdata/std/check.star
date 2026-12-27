load("@std//net.star", "contains", "is_ipv4", "is_ipv6", "netmask", "prefix", net_host = "host")
load("@std//path.star", "basename", "dirname", "is_absolute", path_join = "join")
load("@std//version.star", "at_least", "compare")

# the functions work while a module loads, too
NEW = at_least("1.2", "1.1") and is_ipv4("10.0.0.1") and path_join("a", "b") == "a/b"

def versions():
    order = ["0.9", "1.0-dev", "1.0-alpha.1", "1.0-alpha.2", "1.0b", "1.0c", "1.0.1rc1", "v1.0.1", "1.0.1p1", "1.0.1p2", "1.0.2", "1.0.10", "1.1"]
    for i, a in enumerate(order):
        for j, b in enumerate(order):
            want = 0 if i == j else (-1 if i < j else 1)
            assert_(compare(a, b) == want, "%s and %s: %d" % (a, b, compare(a, b)))
    for a, b in [("2", "2.0.0"), ("1.2.3+build5", "1.2.3"), ("V1.0", "1.0"), ("1.0-RC1", "1.0~rc.1"), ("08.1", "8.1")]:
        assert_(compare(a, b) == 0, "%s is not %s" % (a, b))
    assert_(at_least("8.9p1-3ubuntu0.1", "8.9"))
    assert_(at_least("1.0", "1.0"))
    assert_(not at_least("9.0", "10.0"))
    for bad in ["", "OpenSSH_8.9", "-1", "1" * 257]:
        assert_("is not a version" in attempt(compare, bad, "1").error.message, bad)

def networks():
    assert_(contains("10.0.0.0/24", "10.0.0.255"))
    assert_(contains("10.0.0.5/24", "10.0.0.1"))
    assert_(not contains("10.0.0.0/24", "10.0.1.0"))
    assert_(contains("fd00::/64", "fd00::1"))
    assert_(not contains("::/0", "10.0.0.1"))
    assert_([net_host("10.0.0.9/29", n) for n in (0, 1, 7, -1)] == ["10.0.0.8", "10.0.0.9", "10.0.0.15", "10.0.0.15"])
    assert_(net_host("fd00::/64", 16) == "fd00::10")
    assert_(net_host("fd00::/64", -1) == "fd00::ffff:ffff:ffff:ffff")
    assert_(net_host("10.0.0.7/32", 0) == "10.0.0.7")
    assert_([netmask(n) for n in ("10.0.0.0/8", "10.0.0.0/20", "0.0.0.0/0", "fd00::/64")] == ["255.0.0.0", "255.255.240.0", "0.0.0.0", "ffff:ffff:ffff:ffff::"])
    assert_(prefix("10.0.0.5/24") == 24)
    assert_([is_ipv4(t) for t in ("10.0.0.1", "10.0.0.1/8", "010.0.0.1", "::1", "")] == [True, False, False, False, False])
    assert_([is_ipv6(t) for t in ("10.0.0.1", "::1", "fd00::g")] == [False, True, False])
    for f, args, want in [
        (net_host, ("10.0.0.0/30", 4), "10.0.0.0/30 has 4 addresses: none is number 4"),
        (net_host, ("10.0.0.0/30", -5), "none is number -5"),
        (netmask, ("10.0.0.0",), "is not a network"),
        (prefix, ("10.0.0.0/33",), "is not a network"),
        (contains, ("10.0.0.0/8", "fe80::1%eth0"), "is not an address"),
        (contains, ("10", "10.0.0.1"), "is not a network"),
    ]:
        got = attempt(f, *args)
        assert_(not got.ok and want in got.error.message, "%s: %s" % (args, got))

def paths():
    for parts, want in [(("a", "b"), "a/b"), (("/a/", "b/"), "/a/b/"), (("a", "/b", "c"), "/b/c"), (("", "a", "", "b"), "a/b"), (("/", "a"), "/a"), ((), "")]:
        assert_(path_join(*parts) == want, "%s: %s" % (parts, path_join(*parts)))
    # as dirname(1) and basename(1) of coreutils
    for p, d, b in [("/a/b", "/a", "b"), ("/a/b/", "/a", "b"), ("/a", "/", "a"), ("//a", "/", "a"), ("a", ".", "a"), ("a//b", "a", "b"), ("/", "/", "/"), ("//", "/", "/"), ("", ".", "")]:
        assert_((dirname(p), basename(p)) == (d, b), "%r: %r" % (p, (dirname(p), basename(p))))
    assert_(is_absolute("/a") and not is_absolute("a/b"))

def main(ctx):
    assert_(NEW)
    versions()
    networks()
    paths()
