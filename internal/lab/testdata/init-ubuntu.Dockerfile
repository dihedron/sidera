# the coreutils of 26.04 are written in Rust
FROM ubuntu:26.04
RUN apt-get update && apt-get install -y --no-install-recommends systemd systemd-sysv dbus procps iproute2 unzip curl && rm -rf /var/lib/apt/lists/*
# systemd needs a cgroup tree of its own that it can write to
RUN printf '[Service]\nExecStart=/bin/sleep infinity\nExecReload=/bin/true\n[Install]\nWantedBy=multi-user.target\n' >/etc/systemd/system/lab.service
CMD ["sh", "-c", "mount -o remount,rw /sys/fs/cgroup && exec /sbin/init"]
