FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0
ARG OPENSSH_VERSION=1:10.0p1-7+deb13u4
RUN apt-get update && apt-get install -y --no-install-recommends openssh-server="$OPENSSH_VERSION" openssh-client="$OPENSSH_VERSION" openssh-sftp-server="$OPENSSH_VERSION" libnss-extrausers inotify-tools procps \
    && rm -rf /var/lib/apt/lists/* /etc/ssh/ssh_host_* \
    && sed -i -E '/^(passwd|group|shadow):/s/$/ extrausers/' /etc/nsswitch.conf \
    && mkdir -p /var/lib/extrausers /etc/hostkit-sftp /run/hostkit-sftp /var/lib/hostkit-sftp \
    && for table in passwd group shadow; do ln -sf "/etc/hostkit-sftp/current/$table" "/var/lib/extrausers/$table"; done
COPY sshd_config /etc/ssh/hostkit_sshd_config
COPY healthcheck /usr/local/bin/hostkit-sftp-health
COPY entrypoint /usr/local/bin/hostkit-sftp
ENTRYPOINT ["/usr/local/bin/hostkit-sftp"]
