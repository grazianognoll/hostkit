"""SFTP and disk limits in the standalone Compose smoke flow."""
import os
from pathlib import Path
import subprocess
import tempfile


def verify_sftp(admin, client, tenant_id, system_id, other_id, readiness, container):
    password = os.urandom(24).hex()
    client.poll("me", client.request("/api/me/sftp/password", 202, "POST",
                                    {"new_password": password})["job_id"])
    with tempfile.TemporaryDirectory(prefix="hostkit-sftp-") as directory:
        root = Path(directory)
        askpass = root / "askpass"
        askpass.write_text('#!/bin/sh\nprintf "%s\\n" "$HOSTKIT_SMOKE_SFTP_PASSWORD"\n')
        askpass.chmod(0o700)
        key = root / "id_ed25519"
        subprocess.run(["ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", str(key)],
                       check=True, timeout=15)
        client.poll("me", client.request("/api/me/ssh-keys", 202, "POST", {
            "key_body": key.with_suffix(".pub").read_text().strip()
        })["job_id"])

        def sftp(batch, mode="password", ok=True):
            auth = (["-oBatchMode=no", "-oPreferredAuthentications=password",
                     "-oNumberOfPasswordPrompts=1"] if mode == "password" else
                    ["-oPreferredAuthentications=publickey", "-oIdentitiesOnly=yes", "-i", str(key)])
            command = ["sftp", "-oConnectTimeout=10", "-oStrictHostKeyChecking=accept-new",
                       "-oGlobalKnownHostsFile=/dev/null", f"-oUserKnownHostsFile={root / 'known_hosts'}",
                       "-P", os.getenv("HOSTKIT_SFTP_PORT", "2222"), *auth, "-b", "-",
                       f"{system_id}@127.0.0.1"]
            proc = subprocess.run(command, input=batch.encode(), stdout=subprocess.PIPE,
                                  stderr=subprocess.STDOUT, start_new_session=True, timeout=60,
                                  env={**os.environ, "SSH_ASKPASS": str(askpass), "SSH_ASKPASS_REQUIRE": "force",
                                       "DISPLAY": "hostkit-smoke", "HOSTKIT_SMOKE_SFTP_PASSWORD": password})
            if (proc.returncode == 0) != ok:
                raise RuntimeError(f"SFTP {mode} returned {proc.returncode}: {proc.stdout.decode()}")
            return proc.stdout.decode()

        listing = sftp("pwd\nls /\n")
        if "/web" not in listing or any(name in listing for name in ("/etc", other_id)):
            raise RuntimeError(f"unexpected SFTP root: {listing}")
        for path in ("/etc", f"/../{other_id}", f"/{other_id}"):
            listing = sftp(f"ls {path}\n", ok=False)
            if "Permission denied" in listing or not any(message in listing for message in ("No such file", "not found")):
                raise RuntimeError(f"expected a missing chroot path: {listing}")
        sftp("pwd\n", mode="publickey")

        def status(state):
            job = admin.request("/api/admin/tenants/status", 202, "POST",
                                {"tenant_id": tenant_id, "status": state})
            admin.poll("admin", job["job_id"])

        status("suspended")
        try:
            for mode in ("password", "publickey"):
                rejection = sftp("pwd\n", mode, ok=False)
                if "Permission denied" not in rejection:
                    raise RuntimeError(f"suspended SFTP {mode} login did not reject authentication: {rejection}")
        finally:
            status("active")
        sftp("pwd\n")
        sftp("pwd\n", mode="publickey")

        fixture = root / "oversized"
        with fixture.open("wb") as stream:
            stream.truncate(40 * 1024 * 1024)
        quota = readiness["checks"]["quota_backend"]
        if quota == "loop":
            if readiness["checks"]["mount_propagation"] != "true":
                raise RuntimeError("hard quota reported without shared propagation")
            if "Permission denied" in sftp(f"put {fixture} /web/oversized\n", ok=False):
                raise RuntimeError("SFTP upload failed on permissions before hitting quota")
            home = Path(os.getenv("HOSTKIT_CLIENTS_ROOT", "/srv/clients")) / system_id
            result = container("agent", "env", "LC_ALL=C", "dd", "if=/dev/zero",
                               f"of={home / 'web' / 'full'}", "bs=1048576", "count=40", check=False)
            if result.returncode == 0 or b"No space left on device" not in result.stderr:
                raise RuntimeError(f"expected ext4 ENOSPC, got {result.stderr.decode()}")
            sftp("rm /web/oversized\nrm /web/full\n")
        elif quota == "measure":
            if readiness["checks"]["quota"] != "measurement_only" or not readiness["checks"].get("quota_detail"):
                raise RuntimeError("measurement fallback not reported")
            sftp(f"put {fixture} /web/oversized\n")
            response = client.request("/api/me/sites", 403, "POST", {"name": "overdisk", "runtime": "static"})
            if "disk limit" not in response["error"]:
                raise RuntimeError(f"unexpected panel rejection: {response}")
            sftp("rm /web/oversized\n")
        else:
            raise RuntimeError(f"unexpected quota backend: {quota}")
        print(f"SFTP password and keys, chroot, suspension, and {quota} quota passed.", flush=True)
