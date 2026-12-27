# pkg.package

Makes sure that packages are installed, at a version, or absent.

It uses the package manager of the host: apt, dnf, yum, apk, zypper or pacman, and pkg, pkg_add or pkgin on the BSDs. The names are those of that package manager, and differ between distributions. With present, a package that is installed is left at its version; with latest it is upgraded when the repositories have a newer one, so that a run may change something that the last one left alone.

A version accepts any build of it: "16.4" is also 16.4-1. It may go down as well as up. pacman and the BSDs have only the version of their repositories, and refuse it. Several names are installed or removed in one transaction where the package manager has them.

When an installation fails, the lists of packages are refreshed and it is tried once more; update_cache refreshes them first. With apt, configuration files that somebody changed are kept, and a package manager that is busy is waited for up to two minutes. The module declares the packages in TOOLS, with provides. It needs root to change anything.

Fails:
  With undeclared for a package that the module does not declare. With permission without root, with precondition when a version is asked for and the package manager cannot choose it, and with error when the package does not exist or is not at the version afterwards.

Example:
  pkg.package(h, names = ["postgresql-16", "postgresql-client-16"], _become = True, _timeout = "10m")
