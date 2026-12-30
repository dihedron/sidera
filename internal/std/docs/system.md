# system.hostname

Sets the name of the host, now and for the next boot.

It changes the running system and the file that the next boot reads, also when only one of them differs. It does not touch /etc/hosts: file.line can. It needs root to change anything.

Fails:
  With invalid_argument for what is not a host name, and with permission without root.

Example:
  system.hostname(h, name = "db1", _become = True)

# system.mount

Mounts a file system now and at each start, or makes sure that it is not.

It changes only the line of /etc/fstab with that path; the others and the comments stay as they are. A new line ends in "0 0", so that nothing checks the file system at the start; a line that is there keeps these two fields. The directory must exist: file.directory makes it. It must be empty when something is mounted there for the first time, unless cover is True, as a mount hides what is in it.

A file system is mounted before its line is written, so that the file gets no line that does not work. With state "configured" nothing is mounted: findmnt judges the line, where the host has it. A host may not start with a line that fails: give the option "nofail" for all that the system can do without.

When the options change, it is mounted again with them, while it is in use. Another src is refused while the old one is mounted. An option such as "ro", "nodev", "nosuid", "noexec" or "noatime" is also compared with what is mounted, and not only with the line.

It makes no file system: disk.filesystem does. For swap, pass path = "none" and fstype = "swap"; src then tells the line, and is needed for every state. A password in the options is refused, as every account can read /etc/fstab: name a file that only root can read, such as "credentials=/etc/cifs.secret". The BSDs take no blanks in the names. The options are those of the host's own mount: a tmpfs of 1 MiB is "size=1m" on Linux and FreeBSD, and "-s1m" on NetBSD. It needs root to change anything.

Fails:
  With invalid_argument for unmounting or removing /, /usr, /var, /etc, /boot, /dev, /proc, /sys or /run, and for a password. With precondition when there is no such directory, when it is not empty or is reached through a symbolic link, when something else is mounted there, when the file has two lines for the path, or when findmnt refuses the line. With unsupported when the file system does not take an option. With permission without root.

Example:
  file.directory(h, path = "/srv/data", _become = True)
  system.mount(h, path = "/srv/data", src = "UUID=0b1c8a52-6f0e-4d53-9a53-0d4f7c1e2a11", fstype = "ext4", options = ["noatime", "nofail"], _become = True)

# system.reboot

Restarts the host and waits until it is back.

It waits for a new boot, and not only for an answer, as a host that is going down still answers for a while. It returns as soon as sidera can log in; the services may still be starting, so wait for those with wait_for. It acts each time, needs _become, and does not run in a simulation. With serial, the hosts of a cluster restart one after the other.

Fails:
  With timeout when the host is not back within timeout. With missing_tool when it has no command to restart.

Example:
  system.reboot(h, timeout = "5m", _become = True)
  wait_for(h, port = 5432, timeout = "2m")

# system.sysctl

Sets parameters of the kernel, now and for the next start.

The values for the next start are in a file of /etc/sysctl.d. It sets the parameters that it is given, and leaves the others in the file as they are. Values are compared without regard to white space. A name has dots, or slashes as below /proc/sys, which helps with a name that has a dot in it: "net/ipv4/conf/eth0.100/rp_filter".

The kernel gets the values first: one that it refuses does not get into the file. With live = False only the file is written, for a parameter whose module comes later, or in a container, whose kernel belongs to its host.

Hosts without /etc/sysctl.d, such as the BSDs, have /etc/sysctl.conf only, and it is used whatever file says. It needs root to change anything.

Fails:
  With precondition when a file that is read later sets a parameter to another value, which would win at the next start; when the kernel has no such parameter; or when it makes another value of it. With invalid_argument when the kernel refuses the value. With unsupported when the parameter cannot be changed or read, as in a container. With permission without root.

Example:
  system.sysctl(h, values = {"net.ipv4.ip_forward": "1", "vm.swappiness": "10"}, absent = ["vm.dirty_ratio"], _become = True)
