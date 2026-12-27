"""Manage the isolated local LoopForge workspace shipped in the macOS preview."""
import contextlib
import fcntl
import hashlib
import http.cookiejar
import json
import os
from pathlib import Path
import secrets
import signal
import socket
import ssl
import subprocess
import sys
import tempfile
import time
import urllib.request

resources = Path(__file__).resolve().parent
state = Path(sys.argv[1])
conversation_demo = sys.argv[2:] == ["--conversation-demo"]
enterprise_demo = conversation_demo or sys.argv[2:] == ["--enterprise-demo"]
parent = os.getppid()
os.umask(0o077)
state.mkdir(parents=True, exist_ok=True)
lock = (state / "server.lock").open("a")
fcntl.flock(lock, fcntl.LOCK_EX)
mysql = resources / "mysql"
log = (state / "service.log").open("ab", buffering=0)
env = {"PATH": "/usr/bin:/bin:/usr/sbin:/sbin", "HOME": str(state), "TMPDIR": tempfile.gettempdir()}

def platform_cli_path():
    # Finder launches with a system-only PATH. Keep the service HOME isolated.
    locations = [
        Path("/opt/homebrew/bin"),
        Path("/usr/local/bin"),
        Path.home() / ".local/bin",
        Path("/Applications/Codex.app/Contents/Resources"),
        Path("/Applications/ChatGPT.app/Contents/Resources/codex-cli/CodexCLI.app/Contents/MacOS"),
    ]
    return os.pathsep.join([env["PATH"], *(str(path) for path in locations if path.is_dir())])

def stop(proc):
    if proc.poll() is None:
        proc.terminate()
        try:
            proc.wait(15)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait()

def shutdown(signum, frame):
    raise SystemExit(0)

def run(args, text=None):
    subprocess.run(args, input=text, text=True, cwd=state, env=env, stdout=log, stderr=log, check=True)

def wait(proc, probe):
    until = time.monotonic() + 80
    while time.monotonic() < until and proc.poll() is None:
        try:
            if probe():
                return
        except (OSError, ValueError):
            pass
        time.sleep(.2)
    raise RuntimeError("Local service did not become ready")

def install_observation_columns(sql):
    # Both ALTERs in migration 001 are atomic on the bundled MySQL. Check
    # each column separately so a restart between the statements can resume.
    migration = resources / "001_run_obs_generated_columns.sql"
    statements = "\n".join(line for line in migration.read_text().splitlines()
                           if not line.lstrip().startswith("--")).split(";")
    columns = [("run_telemetry", "adapter"), ("run_logs", "level")]
    alters = [statement.strip() for statement in statements if statement.strip()]
    if len(alters) != len(columns):
        raise RuntimeError("Unexpected desktop observation migration")
    for (table, column), statement in zip(columns, alters):
        if not statement.startswith("ALTER TABLE "+table+"\n  ADD COLUMN "+column+" "):
            raise RuntimeError("Unexpected desktop observation schema")
        query = ("SELECT COUNT(*) FROM information_schema.columns "
                 "WHERE table_schema=DATABASE() AND table_name='%s' AND column_name='%s'" % (table, column))
        found = subprocess.check_output(sql+["loopforge","-BN","-e",query], env=env)
        if found.strip() == b"0":
            run(sql+["loopforge"], statement+";")


def settings():
    target = state / "settings.json"
    if not target.exists():
        with socket.socket() as sock:
            sock.bind(("127.0.0.1", 0))
            port = sock.getsockname()[1]
        value = dict(port=port, db=secrets.token_hex(24), session=secrets.token_hex(32), login=secrets.token_urlsafe(36))
        tmp = target.with_suffix(".tmp")
        tmp.write_text(json.dumps(value))
        tmp.replace(target)
    return json.loads(target.read_text())

for sig in (signal.SIGTERM, signal.SIGINT):
    signal.signal(sig, shutdown)

with contextlib.ExitStack() as stack:
    cfg = settings()
    temp = Path(stack.enter_context(tempfile.TemporaryDirectory(dir="/private/tmp", prefix="meldloop-")))
    sock = temp / "db.sock"
    data = state / "data"
    mysqld = [str(mysql/"bin/mysqld"), "--no-defaults", "--basedir="+str(mysql), "--datadir="+str(data),
              "--skip-networking", "--mysqlx=OFF", "--skip-log-bin", "--socket="+str(sock), "--pid-file="+str(temp/"db.pid")]
    if not data.exists():
        # Publish a complete initialized data directory atomically.
        with tempfile.TemporaryDirectory(dir=state) as staging:
            fresh = Path(staging) / "data"
            run(mysqld + ["--datadir="+str(fresh), "--initialize-insecure"])
            fresh.rename(data)
    db = subprocess.Popen(mysqld, cwd=state, env=env, stdout=log, stderr=log)
    stack.callback(stop, db)
    sql = [str(mysql/"bin/mysql"), "--no-defaults", "--default-character-set=utf8mb4", "--socket="+str(sock), "-uroot"]
    wait(db, lambda: sock.exists() and subprocess.run(sql+["-e","SELECT 1"],env=env,stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL).returncode == 0)
    run(sql, "CREATE DATABASE IF NOT EXISTS loopforge; CREATE USER IF NOT EXISTS 'workspace'@'localhost' IDENTIFIED BY '"+cfg["db"]+"'; GRANT ALL ON loopforge.* TO 'workspace'@'localhost';")
    cert, key = state/"localhost.crt", state/"localhost.key"
    valid = cert.exists() and key.exists() and subprocess.run(
        ["/usr/bin/openssl", "x509", "-in", str(cert), "-noout", "-checkend", "86400"],
        stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL).returncode == 0
    if not valid:
        config = temp/"tls.conf"
        config.write_text("[req]\ndistinguished_name=dn\nx509_extensions=ext\nprompt=no\n[dn]\nCN=localhost\n[ext]\nsubjectAltName=IP:127.0.0.1\nbasicConstraints=CA:TRUE\n")
        run(["/usr/bin/openssl","req","-x509","-nodes","-newkey","rsa:2048","-days","365","-config",str(config),"-keyout",str(key),"-out",str(cert)])
    origin = "https://127.0.0.1:"+str(cfg["port"])
    server_env = dict(env, PATH=platform_cli_path(), AGENTFLOW_SESSION_SECRET=cfg["session"], AGENTFLOW_MYSQL_DSN="workspace:"+cfg["db"]+"@unix("+str(sock)+")/loopforge?parseTime=true&loc=UTC",
                      AGENTFLOW_AUTH_REQUIRED="true", AGENTFLOW_LOCAL_EXECUTION="false", AGENTFLOW_EXECUTE_RUNS="false")
    # The per-installation encryption key stays outside the workspace database.
    vault_key = state / "credential-vault.key"
    if not vault_key.exists():
        with tempfile.NamedTemporaryFile(dir=state, delete=False) as staging:
            staging.write(secrets.token_bytes(32))
        os.replace(staging.name, vault_key)
    server_env["MELDLOOP_CREDENTIAL_SECRET_FILE"] = str(vault_key)
    server_env["MELDLOOP_DESKTOP_HISTORY_ROOT"] = str(state / "recovery-history")
    server_env["MELDLOOP_DESKTOP_LOCAL_REPOSITORIES"] = "1"
    (state / "review-registry").mkdir(mode=0o700, exist_ok=True)
    server_env["MELDLOOP_DESKTOP_REVIEW_REGISTRY"] = str(state / "review-registry")
    server_env["MELDLOOP_DESKTOP_ACCESS_JOURNAL"] = str(state / "enterprise-access.sqlite")
    server_env["MELDLOOP_DESKTOP_AUDIT_GRANT"] = str(state / "enterprise-auditor.json")
    if not enterprise_demo:
        server_env["MELDLOOP_DESKTOP_REPORT_GRANT"] = str(state / "enterprise-reader.json")
    if enterprise_demo:
        server_env["MELDLOOP_ENTERPRISE_DEMO"] = "1"
        server_env["MELDLOOP_ENTERPRISE_MEMBER_AUDIT"] = "view"
    if conversation_demo:
        server_env["MELDLOOP_BOOKING_TOUR_SOCKET"] = str(temp/"booking.sock")
    platform = subprocess.Popen([str(resources/"platform"),"-role","api","-addr",origin.split("//")[1],"-tls-cert",str(cert),"-tls-key",str(key),"-workspaces",str(state/"workspaces")],
                                cwd=state,env=server_env,stdout=log,stderr=log)
    stack.callback(stop, platform)
    jar = http.cookiejar.CookieJar()
    client = urllib.request.build_opener(urllib.request.ProxyHandler({}), urllib.request.HTTPCookieProcessor(jar),
                                         urllib.request.HTTPSHandler(context=ssl.create_default_context(cafile=str(cert))))
    def api(path, body=None):
        req = urllib.request.Request(origin+path, data=json.dumps(body).encode() if body is not None else None,
                                     headers={"Content-Type":"application/json","Origin":origin})
        with client.open(req,timeout=5) as res:
            return json.load(res)
    wait(platform,lambda:api("/api/auth/setup") is not None)
    install_observation_columns(sql)
    initial = api("/api/auth/setup")["needsSetup"]
    api("/api/auth/register" if initial else "/api/auth/password",dict(login="admin",password=cfg["login"]))
    if enterprise_demo:
        admin_cookie = next(c.value for c in jar if c.name == "agentflow_user")
        # This mode always uses its own application support directory.
        if not (state/"platform-catalog.ready").exists():
            run(sql+["loopforge"],(resources/"seed/001_public_catalog.sql").read_text())
            run(sql+["loopforge"],(resources/"seed/003_meldloop_display.sql").read_text())
            (state/"platform-catalog.ready").touch()
        account = "demo-director"
        registered = subprocess.check_output(sql+["loopforge","-BN","-e",
            "SELECT COUNT(*) FROM local_accounts JOIN users ON users.id=local_accounts.user_id WHERE login_name='demo-director'"],env=env).strip()==b"1"
        # A separate random credential keeps the reporting account independent of setup.
        director_secret = state/"director.login"
        if not director_secret.exists():
            director_secret.write_text(secrets.token_urlsafe(36))
        api("/api/auth/password" if registered else "/api/auth/register",
            dict(login=account,password=director_secret.read_text()))
        initialized = subprocess.check_output(sql+["loopforge","-BN","-e",
            "SELECT COUNT(*) FROM projects WHERE id='demo-booking'"],env=env).strip()==b"1"
        if not initialized:
            run(sql+["loopforge"],(resources/"enterprise.sql").read_text())
        if not (state/"audit-demo-initialized").exists():
            from report_access import update
            director_id=int(subprocess.check_output(sql+["loopforge","-BN","-e","SELECT id FROM users WHERE login_name='demo-director'"],env=env))
            update(state,"grant",director_id,account,"audit")
            (state/"audit-demo-initialized").touch()
        run(sql+["loopforge"],(resources/"031_pm_coordination_checks.sql").read_text())
        run(sql+["loopforge"],(resources/"coordination-usage.sql").read_text())
    elif not (state/"public-catalog.ready").exists():
        for src in sorted((resources/"seed").glob("*.sql")):
            run(sql+["loopforge"],src.read_text())
        (state/"public-catalog.ready").touch()
        (state/"meldloop-display.ready").touch()
    elif not (state/"meldloop-display.ready").exists():
        run(sql+["loopforge"], (resources/"seed/003_meldloop_display.sql").read_text())
        (state/"meldloop-display.ready").touch()
    cookie = next(c for c in jar if c.name == "agentflow_user")
    launch = dict(origin=origin, cookie=cookie.value, certificateSHA256=hashlib.sha256(ssl.PEM_cert_to_DER_cert(cert.read_text())).hexdigest())
    member = None
    if enterprise_demo:
        launch["adminCookie"] = admin_cookie
        from member_sample import start_member
        launch["member"], member = start_member(resources,state,temp,sock,cert,key,sql,run,wait,env,log,stack,stop)
    if conversation_demo:
        from booking_tour import serve
        serve(temp/"booking.sock", state, launch, cert, sql, env, stack, log)
    print(json.dumps(launch),flush=True)
    while os.getppid() == parent and db.poll() is None and platform.poll() is None and (member is None or member.poll() is None):
        time.sleep(.5)
