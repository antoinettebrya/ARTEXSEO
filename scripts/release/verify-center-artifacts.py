#!/usr/bin/env python3
"""Exercise extracted, native ARTEXSEO binaries on disposable PostgreSQL."""

import argparse
from contextlib import contextmanager, ExitStack
from hashlib import sha256
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import socket
import subprocess
import tempfile
import threading
import time
from uuid import uuid4
from urllib.error import HTTPError, URLError
from urllib.parse import urljoin, urlsplit
from urllib.request import HTTPRedirectHandler, ProxyHandler, Request, build_opener
from zipfile import ZipFile


PG_IMAGE = "postgres:16-alpine@sha256:f2f98726820d0342055351c6e9d36e705f5bfffb3dd53ff556325114b08afb6d"
API_TIMEOUT = 8


SITE = {
    "id": "archive-fixture", "name": "隔离恢复演练",
    "origin": "https://archive.example.invalid", "market": "CN", "language": "zh-cn",
    "timezone": "UTC", "pages": ["/", "/archive/"],
}
POLICY = {"enabled": False, "routes": SITE["pages"], "batch_size": 2, "interval_hours": 48}

MIGRATIONS = """
SELECT version::text || ':' || COALESCE(name, '') || ':' || COALESCE(checksum, '') FROM public.schema_migrations
UNION ALL SELECT version || ':' || checksum FROM seo.schema_migrations
ORDER BY 1
"""


def require(condition, reason):
    if not condition:
        raise RuntimeError(reason)


def run(*command, **kwargs):
    return subprocess.run(command, check=True, **kwargs)


def read_port():
    with socket.socket() as listener:
        listener.bind(("127.0.0.1", 0))
        return listener.getsockname()[1]


def wait_for(check, description, seconds=60):
    deadline = time.monotonic() + seconds
    while time.monotonic() < deadline:
        value = check()
        if value:
            return value
        time.sleep(0.25)
    raise RuntimeError("timed out waiting for " + description)


def extract(archive, destination):
    with ZipFile(archive) as file:
        for item in file.infolist():
            output = destination / item.filename
            require(not item.filename.startswith("/") and ".." not in Path(item.filename).parts,
                    "archive path escapes its destination")
            mode = item.external_attr >> 16
            require(mode & 0o170000 in (0, 0o100000, 0o040000), "archive contains an unsupported file type")
            target = file.extract(item, destination)
            if not item.is_dir():
                os.chmod(target, mode & 0o777 or 0o644)
        binaries = list(destination.glob("*/artex"))
        require(len(binaries) == 1 and binaries[0].is_file() and os.access(binaries[0], os.X_OK),
                "the platform ZIP must contain one native artex executable")
    return binaries[0]


class Postgres:
    def __init__(self, name, password, port):
        self.name, self.password, self.port = name, password, port

    def sql(self, database, statement):
        return run("docker", "exec", self.name, "psql", "-U", "artex", "-d", database, "-XAtq",
                   "-v", "ON_ERROR_STOP=1", "-c", statement, capture_output=True, text=True).stdout.strip()

    def create(self, database):
        self.sql("postgres", f"CREATE DATABASE {database}")

    def dsn(self, database):
        return f"postgres://artex:{self.password}@127.0.0.1:{self.port}/{database}?sslmode=disable"

    def seed_site_policy(self, database):
        # The fixture establishes the original roster/revision without a
        # production HTTPS install. Only the fresh, disposable DB is writable.
        owner = uuid4()
        settings = json.dumps(POLICY)
        self.sql(database, f"""
            INSERT INTO seo.accounts(id,login,password_hash,created_at)
            VALUES ('{owner}', 'archive-fixture-owner', '$argon2id$v=19$fixture-inactive-login', now());
            INSERT INTO seo.site_memberships(site_id,account_id,role,created_at,updated_at)
            VALUES ('archive-fixture','{owner}','site_owner',now(),now());
            INSERT INTO seo.template_discovery_policies(site_id,revision,actor_id,membership_revision,settings)
            VALUES ('archive-fixture',1,'{owner}',1,'{settings}'::jsonb);
        """)
        return str(owner)

    def migrations(self, database):
        return set(self.sql(database, MIGRATIONS).splitlines())

    def seo_revision(self, database):
        return self.sql(database, """
            SELECT split_part(regexp_replace(max(version), '^migrations/', ''), '_', 1)
            FROM seo.schema_migrations
        """)

    def dump(self, database, destination):
        with destination.open("wb") as output:
            destination.chmod(0o600)
            run("docker", "exec", self.name, "pg_dump", "-U", "artex", "-Fc", database, stdout=output)

    def restore(self, database, dump):
        self.create(database)
        with dump.open("rb") as data:
            run("docker", "exec", "-i", self.name, "pg_restore", "-U", "artex", "--exit-on-error",
                "--single-transaction", "-d", database, stdin=data)


@contextmanager
def postgres():
    name = "artexseo-artifact-" + secrets.token_hex(6)
    password = secrets.token_hex(16)
    run("docker", "run", "--detach", "--name", name, "--publish", "127.0.0.1::5432",
        "--env", "POSTGRES_USER=artex", "--env", f"POSTGRES_PASSWORD={password}",
        "--env", "POSTGRES_HOST_AUTH_METHOD=scram-sha-256", PG_IMAGE, stdout=subprocess.DEVNULL)
    try:
        def up():
            result = subprocess.run(["docker", "exec", name, "pg_isready", "-h", "127.0.0.1", "-U", "artex", "-d", "postgres"],
                                    stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            return result.returncode == 0
        wait_for(up, "disposable PostgreSQL 16")
        bound = run("docker", "port", name, "5432/tcp", capture_output=True, text=True).stdout.strip()
        require(bound.startswith("127.0.0.1:"), "PostgreSQL fixture is expected to bind to loopback only")
        yield Postgres(name, password, int(bound.split(":")[-1]))
    finally:
        run("docker", "rm", "--force", "--volumes", name, stdout=subprocess.DEVNULL)


@contextmanager
def isolated_provider(key):
    hits = []
    reply = {
        "id": "artifact-test", "type": "message", "role": "assistant", "model": "artifact-loopback",
        "content": [{"type": "text", "text": "OK"}], "stop_reason": "end_turn",
        "usage": {"input_tokens": 1, "output_tokens": 1},
    }

    class Provider(BaseHTTPRequestHandler):
        def do_POST(self):
            accepted = urlsplit(self.path).path == "/v1/messages" and self.headers.get("x-api-key") == key
            hits.append(accepted)
            self.rfile.read(min(int(self.headers.get("Content-Length", "0")), 1 << 20))
            self.send_response(200 if accepted else 401)
            self.send_header("Content-Type", "application/json")
            self.end_headers()
            self.wfile.write(json.dumps(reply if accepted else {"error": "wrong fixture credential"}).encode())

        def log_message(self, *_):
            pass

    with ThreadingHTTPServer(("127.0.0.1", 0), Provider) as provider:
        worker = threading.Thread(target=provider.serve_forever, daemon=True)
        worker.start()
        try:
            yield provider.server_port, hits
        finally:
            provider.shutdown()
            worker.join()


class Center:
    def __init__(self, origin, log, expected_version):
        self.origin, self.log, self.expected_version = origin, log, expected_version
        self.token = None
        class LoopbackRedirect(HTTPRedirectHandler):
            def redirect_request(self, request, stream, code, message, headers, destination):
                origin = urlsplit(origin_url)
                target = urlsplit(destination)
                require((target.scheme, target.netloc) == (origin.scheme, origin.netloc),
                        "fixture redirect escaped loopback")
                return super().redirect_request(request, stream, code, message, headers, destination)

        origin_url = origin
        self.opener = build_opener(ProxyHandler({}), LoopbackRedirect())

    def request(self, path, body=None, raw=False):
        headers = {"Accept": "application/json"}
        if self.token:
            headers["Authorization"] = "Bearer " + self.token
        if body is not None:
            headers["Content-Type"] = "application/json"
        target = urljoin(self.origin, path)
        require(urlsplit(target).netloc == urlsplit(self.origin).netloc, "fixture request left its loopback origin")
        request = Request(target, None if body is None else json.dumps(body).encode(), headers)
        with self.opener.open(request, timeout=API_TIMEOUT) as response:
            require(urlsplit(response.url).netloc == urlsplit(self.origin).netloc, "fixture redirect escaped loopback")
            data = response.read(4 << 20)
        return data if raw else json.loads(data)

    def check_ui(self):
        html = self.request("/", raw=True).decode("utf-8")
        asset = re.search(r'["\'](/_next/static/[^"\']+\.js)["\']', html)
        require(asset and len(self.request(asset[1], raw=True)) > 100, "embedded frontend asset did not load")

    def setup(self, password):
        setup_token = re.search(r"Setup token for the /setup page: ([0-9a-f]{32})", self.log.read_text())
        require(setup_token, "clean installation did not emit its one-time setup token")
        self.token = self.request("/api/auth/init", {"password": password, "setup_token": setup_token[1]})["token"]
        self.check_version()

    def login(self, password):
        self.token = self.request("/api/auth/login", {"username": "ARTEX", "password": password})["token"]
        self.check_version()

    def check_version(self):
        health = self.request("/api/health")
        require(health.get("ok") is True and health.get("version") == self.expected_version,
                f"artifact health={health.get('ok')!r} version={health.get('version')!r}; wanted {self.expected_version!r}")

    def seed_site(self):
        profile = self.request("/api/seo/v1/sites", SITE)
        require(profile["id"] == SITE["id"] and profile["version"] == 1, "site registration did not persist")

    def check_site_policy(self, owner):
        sites = self.request("/api/seo/v1/sites")["sites"]
        require(any(site["id"] == SITE["id"] and site["name"] == SITE["name"] and
                    site["origin"] == SITE["origin"] and site["paths"] == SITE["pages"] and
                    site["profile_version"] == 1 for site in sites), "site or scoped paths were not retained")
        policy = self.request(f"/api/seo/v1/sites/{SITE['id']}/template-sources")["policy"]
        require(policy["revision"] == 1 and policy["membership_revision"] == 1 and policy["actor_id"] == owner and
                all(policy["settings"][key] == value for key, value in POLICY.items()),
                "original policy or owner/revision binding was not retained")

    def save_profile(self, url, secret):
        return self.request("/api/llm/profiles", {"name": "artifact-loopback", "format": "anthropic",
                            "base_url": url, "model": "artifact-loopback", "api_key": secret, "streaming": False})["id"]

    def check_stored_credential(self, profile, url, hits):
        previous = len(hits)
        self.request("/api/llm/test", {"provider": "anthropic", "model": "artifact-loopback", "base_url": url,
                                     "profile_id": profile, "streaming": False})
        require(len(hits) == previous + 1 and hits[-1], "stored encrypted key could not be used on the local fixture")


@contextmanager
def center(binary, state, dsn, version, provider_port):
    state.mkdir(parents=True, exist_ok=True)
    (state / "keys").mkdir(exist_ok=True, mode=0o700)
    port = read_port()
    log = state / f"center-{version}.log"
    env = {name: os.environ[name] for name in ("HOME", "PATH", "TMPDIR", "SYSTEMROOT") if name in os.environ}
    env.update(ARTEX_PG_DSN=dsn, ARTEX_JWT_KEY_DIR=str(state / "keys"), ARTEX_SKILL_DIR=str(binary.parent / "skills"),
               ARTEX_LLM_PRIVATE_ENDPOINTS=f"127.0.0.1:{provider_port}", ARTEX_UPDATE_CHECK="0")
    with log.open("w") as diagnostics:
        log.chmod(0o600)
        process = subprocess.Popen([str(binary), "-addr", f"127.0.0.1:{port}", "-data", str(state / "data")],
                                   cwd=binary.parent, env=env, stdout=diagnostics, stderr=diagnostics)
        instance = Center(f"http://127.0.0.1:{port}", log, version)
        try:
            def ready():
                require(process.poll() is None, "artifact process exited before readiness")
                try:
                    health = instance.request("/api/health")
                    instance.request("/api/ready")
                except (HTTPError, URLError, TimeoutError):
                    return False
                require(health == {"ok": True}, "public health leaked version details or was unhealthy")
                return True
            wait_for(ready, "artifact health and readiness")
            instance.check_ui()
            yield instance
        finally:
            if process.poll() is None:
                process.terminate()
                try:
                    process.wait(timeout=20)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait()


def verify(work, pg, old_bin, new_bin, args):
    wp = work / "upgrade"
    password, provider_key = "Rc1!" + secrets.token_hex(16), "fixture-key-" + secrets.token_hex(16)
    pg.create("upgraded")
    pg.create("fresh")
    with isolated_provider(provider_key) as (provider_port, hits):
        url = f"http://127.0.0.1:{provider_port}"
        old, new = args.previous_version.removeprefix("v"), args.candidate_version.removeprefix("v")
        with center(old_bin, wp, pg.dsn("upgraded"), old, provider_port) as app:
            require(pg.seo_revision("upgraded") == args.previous_seo, "previous artifact applied an unexpected SEO migration")
            require(app.request("/api/auth/status") == {"initialized": False}, "previous install was not clean")
            app.setup(password)
            app.seed_site()
            owner = pg.seed_site_policy("upgraded")
            app.check_site_policy(owner)
            profile = app.save_profile(url, provider_key)
            app.check_stored_credential(profile, url, hits)
            secret = pg.sql("upgraded", f"SELECT api_key FROM llm_profiles WHERE id={int(profile)}")
            require(secret.startswith("enc:v1:") and provider_key not in secret, "profile API key was not encrypted at rest")
        print("PASS previous artifact, embedded UI, initialized account and encrypted configuration", flush=True)

        (wp / "data" / "restore-probe.txt").write_text("isolated backup restore evidence\n")
        original_payload = (wp / "data" / "restore-probe.txt").read_bytes()
        signing_key = wp / "keys" / "secret.key"
        require(signing_key.stat().st_mode & 0o077 == 0, "generated at-rest key is not private")
        original_key = sha256(signing_key.read_bytes()).hexdigest()
        previous_migrations = pg.migrations("upgraded")
        pg.dump("upgraded", work / "previous.dump")
        archive = shutil.make_archive(str(work / "workspace"), "gztar", wp)
        Path(archive).chmod(0o600)
        require(Path(archive).stat().st_size > 0, "workspace backup is empty")

        with center(new_bin, wp, pg.dsn("upgraded"), new, provider_port) as app:
            app.login(password)
            app.check_site_policy(owner)
            app.check_stored_credential(profile, url, hits)
            migrations = pg.migrations("upgraded")
            require(previous_migrations <= migrations, "upgrade rewrote published migration records")
            require(pg.seo_revision("upgraded") == args.candidate_seo, "upgrade did not apply expected SEO migration")
        with center(new_bin, wp, pg.dsn("upgraded"), new, provider_port) as app:
            app.login(password)
            require(pg.migrations("upgraded") == migrations, "candidate startup did not preserve migration idempotence")
        print("PASS candidate upgrade, original login/secret, site policy and idempotent migration", flush=True)

        with center(new_bin, work / "fresh", pg.dsn("fresh"), new, provider_port) as app:
            require(app.request("/api/auth/status") == {"initialized": False}, "candidate fresh install was already initialized")
            if args.candidate_bridge_zip is not None:
                expected_bridge = args.candidate_bridge_zip.read_bytes()
                require(app.request("/downloads/artexseo-bridge.zip", raw=True) == expected_bridge,
                        "candidate Bridge download differs from the release plugin archive")
                print("PASS embedded WordPress Bridge download matches the release plugin ZIP", flush=True)
            app.setup("Fresh!" + secrets.token_hex(16))
            require(pg.seo_revision("fresh") == args.candidate_seo and pg.migrations("fresh") == migrations,
                    "fresh and upgraded candidates did not reach the same migration set")
        print("PASS candidate clean install, embedded UI and migration parity", flush=True)

        restored = work / "restored"
        restored.mkdir()
        shutil.unpack_archive(archive, restored)
        pg.restore("restored", work / "previous.dump")
        with center(old_bin, restored, pg.dsn("restored"), old, provider_port) as app:
            app.login(password)
            app.check_site_policy(owner)
            app.check_stored_credential(profile, url, hits)
            require(pg.migrations("restored") == previous_migrations, "restored database migration inventory changed")
            restored_key = restored / "keys" / "secret.key"
            require((restored / "data" / "restore-probe.txt").read_bytes() == original_payload and
                    restored_key.stat().st_mode & 0o077 == 0 and
                    sha256(restored_key.read_bytes()).hexdigest() == original_key,
                    "restored workspace files or key do not match the backup point")
        print("PASS full backup restore and version rollback with original site policy, login and encrypted credential", flush=True)
        require(hits == [True, True, True], "unexpected request count for the loopback-only provider")
        print("PASS 3 loopback provider requests; external providers and production WordPress writes: 0", flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--previous-zip", type=Path, required=True)
    parser.add_argument("--previous-version", required=True)
    parser.add_argument("--previous-seo", default="0063")
    parser.add_argument("--candidate-zip", type=Path, required=True)
    parser.add_argument("--candidate-version", default="v1.0.0-rc.2")
    parser.add_argument("--candidate-seo", required=True)
    parser.add_argument("--candidate-bridge-zip", type=Path)
    args = parser.parse_args()
    for candidate in (args.previous_version, args.candidate_version):
        require(re.fullmatch(r"[A-Za-z0-9.-]{1,80}", candidate), "unsafe version argument")
    for revision in (args.previous_seo, args.candidate_seo):
        require(re.fullmatch(r"[0-9]{4}", revision), "expected four-digit SEO migration number")
    with ExitStack() as stack:
        temp = Path(stack.enter_context(tempfile.TemporaryDirectory(prefix="artexseo-center-artifacts-")))
        old = extract(args.previous_zip, temp / "old-app")
        new = extract(args.candidate_zip, temp / "new-app")
        pg = stack.enter_context(postgres())
        verify(temp, pg, old, new, args)


if __name__ == "__main__":
    main()
