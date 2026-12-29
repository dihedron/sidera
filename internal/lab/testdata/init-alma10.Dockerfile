FROM almalinux:10
RUN dnf install -y systemd procps-ng iproute unzip util-linux && dnf clean all
# systemd needs a cgroup tree of its own that it can write to
RUN printf '[Service]\nExecStart=/bin/sleep infinity\nExecReload=/bin/true\n[Install]\nWantedBy=multi-user.target\n' >/etc/systemd/system/lab.service
CMD ["sh", "-c", "mount -o remount,rw /sys/fs/cgroup && exec /sbin/init"]
