FROM almalinux:10
RUN dnf install -y openssh-server sudo && ssh-keygen -A
RUN useradd -m deploy && echo 'deploy ALL=(ALL) NOPASSWD: ALL' >/etc/sudoers.d/deploy
RUN useradd -m asks && echo 'asks:pw-for-lab' | chpasswd && echo 'asks ALL=(ALL) ALL' >/etc/sudoers.d/asks
COPY --chmod=644 id.pub /etc/ssh/lab_keys
RUN rm -f /run/nologin
CMD ["/usr/sbin/sshd", "-D", "-e", "-o", "AuthorizedKeysFile=/etc/ssh/lab_keys"]
