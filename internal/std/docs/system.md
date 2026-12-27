# system.hostname

Sets the name of the host, now and for the next boot.

It changes the running system and the file that the next boot reads, also when only one of them differs. It does not touch /etc/hosts: file.line can. It needs root to change anything.

Fails:
  With invalid_argument for what is not a host name, and with permission without root.

Example:
  system.hostname(h, name = "db1", _become = True)

# system.reboot

Restarts the host and waits until it is back.

It waits for a new boot, and not only for an answer, as a host that is going down still answers for a while. It returns as soon as sidera can log in; the services may still be starting, so wait for those with wait_for. It acts each time, needs _become, and does not run in a simulation. With serial, the hosts of a cluster restart one after the other.

Fails:
  With timeout when the host is not back within timeout. With missing_tool when it has no command to restart.

Example:
  system.reboot(h, timeout = "5m", _become = True)
  wait_for(h, port = 5432, timeout = "2m")
