FROM ubuntu:26.04
RUN apt-get update && apt-get install -y --no-install-recommends openssh-server sudo-rs python3 python3-apt systemd systemd-sysv dbus procps unzip bzip2 xz-utils cron && mkdir -p /run/sshd && ssh-keygen -A
RUN useradd -m -s /bin/bash deploy && echo "deploy ALL=(ALL) NOPASSWD: ALL" >/etc/sudoers.d/deploy
RUN printf "[Service]\\nExecStart=/bin/sleep infinity\\nExecReload=/bin/true\\n[Install]\\nWantedBy=multi-user.target\\n" >/etc/systemd/system/lab.service
RUN systemctl disable ssh.socket; systemctl enable ssh.service
COPY --chmod=644 id.pub /etc/ssh/lab_keys
RUN printf "AuthorizedKeysFile /etc/ssh/lab_keys\\nMaxStartups 100\\nInclude /etc/ssh/lab_port\\n" >/etc/ssh/sshd_config.lab && cat /etc/ssh/sshd_config >>/etc/ssh/sshd_config.lab && mv /etc/ssh/sshd_config.lab /etc/ssh/sshd_config
CMD ["/usr/sbin/sshd", "-D", "-e"]
