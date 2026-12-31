FROM almalinux:10
RUN dnf install -y openssh-server sudo python3 python3-dnf systemd procps-ng util-linux unzip bzip2 cronie && ssh-keygen -A
RUN useradd -m -s /bin/bash deploy && echo "deploy ALL=(ALL) NOPASSWD: ALL" >/etc/sudoers.d/deploy
RUN printf "[Service]\\nExecStart=/bin/sleep infinity\\nExecReload=/bin/true\\n[Install]\\nWantedBy=multi-user.target\\n" >/etc/systemd/system/lab.service
# where Docker's host has AppArmor, its profile of unix_chkpwd reaches into a
# container with systemd, and forbids to read a file without permissions
RUN rm -f /run/nologin && chmod 600 /etc/shadow
COPY --chmod=644 id.pub /etc/ssh/lab_keys
RUN printf "AuthorizedKeysFile /etc/ssh/lab_keys\\nMaxStartups 100\\nInclude /etc/ssh/lab_port\\n" >/etc/ssh/sshd_config.lab && cat /etc/ssh/sshd_config >>/etc/ssh/sshd_config.lab && mv /etc/ssh/sshd_config.lab /etc/ssh/sshd_config
CMD ["/usr/sbin/sshd", "-D", "-e"]
