FROM ghcr.io/docker-mailserver/docker-mailserver:17.0.0

LABEL org.hostkit.dms.file-provisioner="v1"

COPY harden-file-provisioner.py /usr/local/bin/hostkit-harden-file-provisioner.py
RUN ["python3", "/usr/local/bin/hostkit-harden-file-provisioner.py"]
