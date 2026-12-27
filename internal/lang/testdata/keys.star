load("@op//t", "t")

def main(ctx):
    t.all(name = "a")
    t.all(name = "a")
    join([spawn(lambda: t.all(name = "a")), spawn(lambda: t.all(name = "a"))])
