# facts.gather

Collects facts about the host: its system, hardware, network, mounts, packages and services.

It collects only the subsets that the course names, in one round trip, and nothing is gathered unless it is called. The fields of the subsets that were not asked for are None, or empty. os is quick; packages and services may take a while on a large system.

What the host does not say is left empty, with a warning in the events when a whole subset cannot be read. The services are known for systemd, OpenRC and the BSDs.

Fails:
  With invalid_argument for an unknown subset.

Example:
  if facts.gather(h, subsets = ["os"]).out.os.family == "debian":
      pkg.package(h, name = "apache2", _become = True)

# facts.tools

Looks for commands on the host.

It is for the tools that a module declares as optional: with the answer it picks its way. The tools that are required need no call, as the run looks for them before the first operation of the module. In paths, a command that is built into the shell has its name for a path.

Fails:
  With invalid_argument for more than 64 names, one given twice or one that is not the name of a command. With undeclared for a tool that the module does not declare in TOOLS.

Example:
  if "jq" in facts.tools(h, names = ["jq"]).out.paths:
      log.info("jq is there", host = h.name)

# facts.getent

Looks an entry up in a system database: users, groups, hosts, services or protocols.

It asks what the host itself would ask, so an account of a directory service such as LDAP is found too, where getent exists; without it, only the files of /etc are read. An entry that is not there is an answer: found is False. The fields of passwd and group are those between the colons.

Example:
  entry = facts.getent(h, db = "passwd", key = "shop").out
  home = entry.fields[5] if entry.found else "/srv/shop"
