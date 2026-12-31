# service.service

Makes sure that a service runs or not, and starts at boot or not.

It uses the init system of the host: systemd, OpenRC, SysV, runit or that of the BSDs. What is not given stays as it is. It does not restart a service that runs already: after a change of its configuration, use service.restart.

With systemd only, daemon_reload has it read the units again, if the file of this one changed, before anything else; use it after writing a unit. masked stops anything from starting the service, also one that does not exist yet, which keeps a package from starting it as it is installed. masked = False alone is content without the service, as there is nothing left to undo.

In a simulation, a service that does not exist is only a warning: an earlier step of the course may bring it.

Fails:
  With precondition when there is no such service, or when daemon_reload is asked of a host without systemd. With unsupported when masked is. With invalid_argument when a masked service should start. With error when it does not start or stop; "journalctl -u NAME" on the host says why.

Example:
  service.service(h, name = "shop", state = "started", enabled = True, daemon_reload = True, _become = True)

# service.restart

Restarts a service.

It acts each time, so call it only after a change, as in the example. A service that is stopped is started. It does not run in a simulation.

Fails:
  With precondition when there is no such service, and with error when it does not restart; it may then be stopped.

Example:
  if file.content(h, path = "/etc/shop.conf", data = conf, _become = True).changed:
      service.restart(h, name = "shop", _become = True)

# service.reload

Has a service read its configuration again, without stopping it.

Not every service can: with others it fails, and service.restart is the way. It acts each time, so call it only after a change. It does not run in a simulation.

Fails:
  With precondition when there is no such service, and with error when it cannot reload or does not run.

Example:
  if file.content(h, path = "/etc/nginx/conf.d/shop.conf", data = conf, _become = True).changed:
      service.reload(h, name = "nginx", _become = True)
