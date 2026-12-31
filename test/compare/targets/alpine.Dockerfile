FROM alpine:3
# sudo, as ansible-core knows no doas
RUN apk add --no-cache openssh-server sudo python3 openrc tar unzip && ssh-keygen -A
RUN adduser -D deploy && passwd -u deploy && echo "deploy ALL=(ALL) NOPASSWD: ALL" >/etc/sudoers.d/deploy
RUN printf '#!/sbin/openrc-run\ncommand=/bin/sleep\ncommand_args=infinity\ncommand_background=true\npidfile=/run/lab.pid\nextra_started_commands=reload\nreload() { true; }\n' >/etc/init.d/lab && chmod 755 /etc/init.d/lab
COPY --chmod=644 id.pub /etc/ssh/lab_keys
RUN printf "AuthorizedKeysFile /etc/ssh/lab_keys\\nMaxStartups 100\\nInclude /etc/ssh/lab_port\\n" >/etc/ssh/sshd_config.lab && cat /etc/ssh/sshd_config >>/etc/ssh/sshd_config.lab && mv /etc/ssh/sshd_config.lab /etc/ssh/sshd_config
CMD ["/usr/sbin/sshd", "-D", "-e"]
