group("dmz", jump = "bastion", become_password = secret("env:SUDO"), ssh_key = secret("file:secrets/id"))
host("bastion", groups = ["dmz"])
host("web", groups = ["dmz"], password = secret("env:PW"),
     host_key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIE5i3JjDUaFwYb/wsfX2e/7oPtvcZMzxoQ+NyO4Y53UT root@web\n")
