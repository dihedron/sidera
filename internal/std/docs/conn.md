# conn.ping

Proves that the host can be reached and runs scripts.

It logs in, or uses the connection that is open, and runs a script that does nothing but say who it runs as. With _become it proves that this works too.

Fails:
  With unreachable when there is no connection or no login, and with become_failed when the other account cannot be had.

Example:
  log.info("root on %s" % h.name, user = conn.ping(h, _become = True).out.user)
