#!/usr/bin/env python3
"""Exercise an empty disposable Compose project, including normal TOTP enrollment."""
import base64
import datetime
import hashlib
import hmac
import http.cookiejar
import json
import os
from pathlib import Path
import re
import secrets
import subprocess
import sys
import time
import urllib.error
import urllib.request

ROOT = Path(__file__).resolve().parent.parent
STANDALONE = os.getenv("HOSTKIT_SMOKE_STANDALONE") == "1"
COMPOSE = ["docker", "compose", "-p", os.getenv("HOSTKIT_SMOKE_PROJECT", "hostkitsmoke")]
for compose_file in os.getenv("COMPOSE_FILE", "docker-compose.yml:deploy/compose.smoke.yml").split(":"):
    COMPOSE += ["-f", compose_file]
BASE = os.getenv("HOSTKIT_SMOKE_URL", "http://localhost:3000")
ORIGIN = "http://localhost:3000"


class API:
    def __init__(self, base=BASE):
        self.base = base
        self.http = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
        self.csrf = ""

    def request(self, path, expected=200, method="GET", body=None):
        headers = {"Origin": ORIGIN, "X-CSRF-Token": self.csrf}
        data = None
        if body is not None:
            headers["Content-Type"] = "application/json"
            data = json.dumps(body).encode()
        request = urllib.request.Request(self.base + path, data, headers, method=method)
        try:
            response = self.http.open(request, timeout=30)
        except urllib.error.HTTPError as error:
            response = error
        with response:
            raw = response.read()
            if response.code != expected:
                try:
                    detail = json.loads(raw).get("error", "")
                except (ValueError, AttributeError):
                    detail = ""
                raise RuntimeError(f"{method} {path}: HTTP {response.code}, expected {expected}: {detail}")
            return json.loads(raw) if raw else None

    def poll(self, scope, job):
        timeout = time.monotonic() + 180
        while time.monotonic() < timeout:
            result = self.request(f"/api/{scope}/jobs/{job}")
            status = result.get("Status", result.get("status"))
            if status == "succeeded":
                return result
            if status in {"failed", "dead", "canceled"}:
                raise RuntimeError(f"job {job} {status}: {result.get('Error', result.get('error'))}")
            time.sleep(2)
        raise RuntimeError(f"job {job} did not complete")


def panel_password():
    return "Aa1" + secrets.token_hex(16)


def totp(secret):
    key = base64.b32decode(secret + "=" * (-len(secret) % 8))
    counter = (int(time.time()) // 30).to_bytes(8, "big")
    mac = hmac.new(key, counter, hashlib.sha1).digest()
    offset = mac[-1] & 15
    return f"{(int.from_bytes(mac[offset:offset+4], 'big') & 0x7fffffff) % 1000000:06d}"


def container(service, *args, stdin=None, env=None, check=True):
    variables = [flag for key in (env or {}) for flag in ("-e", key)]
    result = subprocess.run(COMPOSE + ["exec", "-T", *variables, service, *args], input=stdin,
                            cwd=ROOT, env={**os.environ, **(env or {})}, stdout=subprocess.PIPE,
                            stderr=None if check else subprocess.PIPE, timeout=60, check=check)
    return result.stdout if check else result


def main():
    def setting(name):
        return os.getenv(name) or next(
            line.split("=", 1)[1] for line in (ROOT / ".env").read_text().splitlines()
            if line.startswith(name + "="))

    password = setting("HOSTKIT_ADMIN_PASSWORD")
    if not STANDALONE:
        print("The disposable development agent runs without host accounts, quotas, sshd or ACME.", flush=True)
    health = API(os.getenv("HOSTKIT_SMOKE_API_URL", "http://127.0.0.1:8080"))
    health.request("/healthz")
    readiness = health.request("/readyz")
    if STANDALONE and (readiness["host_mode"] != "container" or readiness["checks"]["sftp"] != "ok"):
        raise RuntimeError("standalone readiness did not report healthy SFTP")
    admin = API()
    login = {"username": "admin", "password": password}
    admin.request("/api/admin/plans", 401)
    pending = admin.request("/api/auth/login", 403, "POST", login)
    admin.csrf = pending["csrf_token"]
    admin.request("/api/admin/plans", 403)
    factor = admin.request("/api/auth/mfa/totp/enroll", method="POST")
    admin.request("/api/auth/mfa/totp/verify", method="POST",
                  body={"factor_id": factor["factor_id"], "code": totp(factor["secret"])})
    admin.request("/api/auth/login", 401, "POST", login)
    admin.csrf = admin.request("/api/auth/login", method="POST",
                               body={**login, "totp_code": totp(factor["secret"])})["csrf_token"]
    if STANDALONE:
        admin.request("/api/admin/plans/1", 200, "PUT",
                      {"name": "Default", "slug": "default", "limits": {"max_disk_mb": 32}})
    tenant_password = panel_password()
    tenant_name = "ci-smoke"
    created = admin.request("/api/admin/tenants", 202, "POST",
                            {"client_name": tenant_name, "password": tenant_password})
    admin.poll("admin", created["job_id"])
    tenant_id = created["tenant"]["ID"]
    activation = admin.request("/api/admin/tenants/status", 202, "POST",
                               {"tenant_id": tenant_id, "status": "active"})
    admin.poll("admin", activation["job_id"])
    system_id = created["tenant"]["SystemID"]
    if not re.fullmatch(r"t[0-9a-f]{16}", system_id):
        raise RuntimeError("invalid provisioned tenant system ID")
    admin.request(f"/api/admin/tenants/{tenant_id}/features", method="PATCH",
                  body={"features": [{"feature_name": "mysql", "enabled": True},
                                     {"feature_name": "postgres", "enabled": True}]})
    client = API()
    client.csrf = client.request("/api/auth/login", method="POST",
                                 body={"username": tenant_name, "password": tenant_password})["csrf_token"]
    tenant_path = f"/api/admin/tenants/{tenant_id}"
    client.request(tenant_path, 403)
    client.request(tenant_path + "/billing/outbox", 403)
    if admin.request(tenant_path)["Status"] != "active":
        raise RuntimeError("tenant did not reach active status")
    plan_body = {"name": "Smoke plan", "slug": "ci-smoke-plan", "limits": {"max_sites": 4}}
    if STANDALONE:
        plan_body["limits"]["max_disk_mb"] = 32
    admin.request("/api/admin/plans", 400, "POST", {**plan_body, "slug": "../invalid"})
    plan = admin.request("/api/admin/plans", 201, "POST", plan_body)
    plan_path = f"/api/admin/plans/{plan['id']}"
    admin.request(plan_path, 200, "PUT", {**plan_body, "name": "Updated smoke plan"})
    assignment = tenant_path + "/plan"
    inherited = admin.request(assignment)["plan"]["id"]
    admin.request(assignment, method="PATCH", body={"plan_id": plan["id"], "overrides": {"max_sites": 0}})
    admin.request(plan_path, 409, "DELETE")
    client.request("/api/me/sites", 403, "POST", {"name": "blocked", "runtime": "static"})
    admin.request(assignment, method="PATCH", body={"overrides": {"max_sites": None}})
    if admin.request(assignment)["effective_limits"]["max_sites"] != 4:
        raise RuntimeError("cleared override did not inherit its plan limit")
    admin.request(assignment, method="PATCH", body={"plan_id": inherited})
    admin.request(plan_path, 204, "DELETE")
    events = admin.request(tenant_path + "/billing/outbox")["events"]
    if not any(event["type"] == "tenant.created" and event["tenant_id"] == tenant_id for event in events):
        raise RuntimeError("tenant creation missing from its outbox")
    admin.request("/api/admin/billing/outbox")
    today = datetime.datetime.now(datetime.timezone.utc).date()
    admin.request(tenant_path + f"/billing/usage?from={today}&to={today + datetime.timedelta(days=1)}")
    site = client.request("/api/me/sites", 201, "POST", {"name": "smoke", "runtime": "static"})
    site_path = f"/api/me/sites/{site['ID']}"
    try:
        client.poll("me", client.request(site_path + "/deploy", 202, "POST")["job_id"])
        if STANDALONE:
            from smoke_standalone_sftp import verify_sftp
            other = admin.request("/api/admin/tenants", 202, "POST",
                                  {"client_name": "ci-other", "password": panel_password()})
            admin.poll("admin", other["job_id"])
            verify_sftp(admin, client, tenant_id, system_id, other["tenant"]["SystemID"],
                        readiness, container)
        root = os.getenv("HOSTKIT_CLIENTS_ROOT" if STANDALONE else "HOSTKIT_SMOKE_CLIENTS_ROOT", "/srv/clients")
        home = f"{root}/{system_id}"
        index = f"{home}/sites/{site['ID']}/public/index.html"
        fixture = b"hostkit-restic-round-trip\n"
        container("agent", "tee", "--", index, stdin=fixture)
        def provision_database(name):
            database = client.request("/api/me/databases", 202, "POST", {"name": name, "engine": "mysql"})
            admin.poll("admin", database["job_id"])
            db = database["database"]
            if db["DBName"] != f"{system_id}_{name}":
                raise RuntimeError("invalid managed database name")
            user_password = secrets.token_hex(24)
            account = client.request("/api/me/database-users", 202, "POST",
                                     {"name": name, "engine": "mysql", "password": user_password})
            admin.poll("admin", account["job_id"])
            user = account["user"]
            if user["Username"] != f"{system_id}_{name}":
                raise RuntimeError("invalid managed database user")
            grant = client.request("/api/me/database-grants", 202, "POST",
                                   {"database_id": db["ID"], "user_id": user["ID"], "privilege": "ALL"})
            admin.poll("admin", grant["job_id"])
            return db, user["Username"], user_password

        def sql(db, username, password, statement):
            return container("mysql", "mysql", "--protocol=socket", "--batch", "--skip-column-names",
                             f"--user={username}", "--", db["DBName"], stdin=statement,
                             env={"MYSQL_PWD": password})

        db, username, db_password = provision_database("smoke")
        sql(db, username, db_password, b"""
CREATE TABLE smoke_fixture (msg varchar(60));
INSERT INTO smoke_fixture VALUES ('hostkit-mysql-round-trip');
""")

        def provision_postgres(name):
            result = client.request("/api/me/databases", 202, "POST", {"name": name, "engine": "postgres"})
            admin.poll("admin", result["job_id"])
            db = result["database"]
            if db["DBName"] != f"{system_id}_{name}":
                raise RuntimeError("invalid managed PostgreSQL database name")
            return db

        def psql(db, statement):
            return container("customer-postgres", "psql", "--no-psqlrc", "--no-password", "--quiet",
                             "--tuples-only", "--no-align", "--set=ON_ERROR_STOP=1",
                             "--username=hostkit_agent", f"--dbname={db['DBName']}", stdin=statement,
                             env={"PGPASSWORD": setting("HOSTKIT_CUSTOMER_PG_PASSWORD")})

        pg_source = provision_postgres("pgsource")
        psql(pg_source, b"""
CREATE TABLE public.smoke_fixture (msg text);
INSERT INTO public.smoke_fixture VALUES ('hostkit-postgres-round-trip');
""")
        backups = f"/api/admin/backups?tenant_id={tenant_id}"
        admin.poll("admin", admin.request(backups, 202, "POST", {"action": "backup"})["job_id"])
        snapshots = admin.request(backups + "&target=local")["snapshots"]

        def restore(kind, resource_id, asset_name, mode, destination_id=None):
            ids = [s["id"] for s in snapshots if s["tags"] == [f"{kind}:{asset_name}"]]
            if len(ids) != 1:
                raise RuntimeError(f"expected one {kind} snapshot")
            selection = {"kind": kind, "resource_id": resource_id, "mode": mode,
                         "snapshot": ids[0], "target": "local", "confirm": True}
            if destination_id is not None:
                selection["destination_id"] = destination_id
            return admin.poll("admin", admin.request(backups, 202, "POST",
                                                     {"action": "restore", "restore": selection})["job_id"])

        container("agent", "tee", "--", index, stdin=b"changed after backup\n")
        restore("web", site["ID"], site["ID"], "replace")
        if container("agent", "cat", "--", index) != fixture:
            raise RuntimeError("restored webroot bytes differ from the original")
        destination, reader, reader_password = provision_database("restored")
        import_user = f"{system_id}_import"
        import_password = secrets.token_hex(24)
        # Operator-created import account is limited to the destination and the
        # development agent's management-network address.
        account = f"'{import_user}'@'172.31.250.2'"
        database_grant = destination["DBName"].replace("_", r"\_")
        sql(destination, "root", setting("MYSQL_ROOT_PASSWORD"), (
            f"CREATE USER {account} IDENTIFIED BY '{import_password}' REQUIRE SSL;"
            f"GRANT ALL PRIVILEGES ON `{database_grant}`.* TO {account};"
        ).encode())
        credentials_dir = "/var/lib/hostkit-backups/import"
        container("agent", "install", "-d", "-m", "0700", "--", credentials_dir)
        credentials = f"{credentials_dir}/mysql-{destination['DBName']}.json"
        container("agent", "install", "-m", "0600", "--", "/dev/null", credentials)
        try:
            container("agent", "tee", "--", credentials,
                      stdin=json.dumps({"user": import_user, "password": import_password}).encode())
            restore("mysql", db["ID"], db["DBName"], "import", destination["ID"])
        finally:
            container("agent", "rm", "-f", "--", credentials)
        if sql(destination, reader, reader_password,
               b"SELECT msg FROM smoke_fixture;") != b"hostkit-mysql-round-trip\n":
            raise RuntimeError("restored MySQL row differs from the original")
        pg_stage = provision_postgres("pgstage")
        pg_user = f"{system_id}_pgimport"
        pg_password = secrets.token_hex(24)
        psql(pg_stage, (
            f"CREATE ROLE {pg_user} LOGIN PASSWORD '{pg_password}';"
            f'GRANT CONNECT ON DATABASE "{pg_stage["DBName"]}" TO "{pg_user}";'
            f'GRANT USAGE, CREATE ON SCHEMA public TO "{pg_user}";'
        ).encode())
        credentials = f"{credentials_dir}/postgres-{pg_stage['DBName']}.json"
        container("agent", "install", "-m", "0600", "--", "/dev/null", credentials)
        try:
            container("agent", "tee", "--", credentials,
                      stdin=json.dumps({"user": pg_user, "password": pg_password}).encode())
            restore("postgres", pg_source["ID"], pg_source["DBName"], "import", pg_stage["ID"])
        finally:
            container("agent", "rm", "-f", "--", credentials)
        if psql(pg_stage, b"SELECT msg FROM public.smoke_fixture;") != b"hostkit-postgres-round-trip\n":
            raise RuntimeError("restored PostgreSQL row differs from the original")
        history = admin.request(backups)["runs"]
        for engine, live, staged in (("mysql", db, destination), ("postgres", pg_source, pg_stage)):
            expected = {"engine": engine, "original": live["DBName"], "staging": staged["DBName"]}
            if not any(run.get("cutover") == expected for run in history):
                raise RuntimeError(f"{engine} staging history did not offer cutover")
        print("Fresh install, MFA, plans and outbox, site provisioning, live web restore, and MySQL/PostgreSQL staging passed.")
    finally:
        failed = sys.exc_info()[0] is not None
        try:
            client.poll("me", client.request(site_path, 202, "DELETE")["job_id"])
        except Exception as cleanup_error:
            if not failed:
                raise
            print(f"Site cleanup: {cleanup_error}", file=sys.stderr)


if __name__ == "__main__":
    main()
