load("@op//cmd", "cmd")
load("@op//file", "file")

REQUIRES = requires(sidera = "[0.13.0,)")

def main(ctx):
    h = host("a", address = "192.0.2.1")
    cmd.sh(h, src = "lf.sh")
    cmd.sh(h, src = "crlf.sh")
    file.copy(h, src = "crlf.sh", dest = "/x")
