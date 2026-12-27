"""Start the local member service and prepare the booking project's two sources."""
import base64
import hashlib
import http.cookiejar
import json
import secrets
import shutil
import socket
import ssl
import subprocess
import time
import urllib.request
import uuid


def start_member(resources, state, temp, sock, cert, key, sql, run, wait, env, log, stack, stop):
    password_file = state / "member-db.secret"
    if not password_file.exists():
        password_file.write_text(secrets.token_hex(32))
    password = password_file.read_text()
    run(sql, "CREATE DATABASE IF NOT EXISTS member_sample; CREATE USER IF NOT EXISTS 'member_sample'@'localhost' IDENTIFIED BY '"+password+"'; GRANT ALL ON member_sample.* TO 'member_sample'@'localhost';")
    for migration in sorted((resources/"member-migrations").glob("*.sql")):
        run(sql+["member_sample"], migration.read_text())
    with socket.socket() as port:
        port.bind(("127.0.0.1",0))
        address = "127.0.0.1:"+str(port.getsockname()[1])
    origin = "https://"+address
    issuer = "https://meldloop-member-sample.invalid"
    identity = temp/"member.key"
    public = temp/"member.pub"
    run(["/usr/bin/openssl","genrsa","-out",str(identity),"2048"])
    run(["/usr/bin/openssl","rsa","-in",str(identity),"-pubout","-out",str(public)])
    dsn = temp/"member.dsn"
    dsn.write_text("member_sample:"+password+"@unix("+str(sock)+")/member_sample?parseTime=true&loc=UTC&charset=utf8mb4")
    secret = temp/"member.session"
    secret.write_bytes(secrets.token_bytes(32))
    config = temp/"member.json"
    registry = state/"member-reviews"
    registry.mkdir(exist_ok=True)
    archive = resources/"fixed-booking"
    sample = json.loads((archive/"sample.json").read_text())
    archive_id = str(uuid.UUID(sample["project"]))
    archived = subprocess.check_output(sql+["member_sample","-BN","-e",
        "SELECT COUNT(*) FROM pm_projects WHERE project_id='"+archive_id+"'"],env=env).strip()==b"1"
    # The platform tables are created by the member service on its first launch.
    # Restore immutable objects before the project becomes visible.
    archive_ready = state/("fixed-booking-"+archive_id+".ready")
    if not archive_ready.exists():
        shutil.copytree(archive/"registry",registry,dirs_exist_ok=True)
    hosted = resources/"hosted-delivery.json"
    delivery_records = [json.loads(hosted.read_text())] if hosted.is_file() else []
    config.write_text(json.dumps(dict(hosted_deliveries=delivery_records,address=address,origin=origin,issuer=issuer,audience="member-demo",key_id="local",
        public_key_file=str(public),dsn_file=str(dsn),session_secret_file=str(secret),tls_cert_file=str(cert),
        tls_key_file=str(key),credential_slots={},review_registry=str(registry),impact_verifiers={archive_id:sample["verifier"]})))
    proc = subprocess.Popen([resources/"member","--config",config],env=env,stdout=log,stderr=log)
    stack.callback(stop,proc)
    jar = http.cookiejar.CookieJar()
    client = urllib.request.build_opener(urllib.request.ProxyHandler({}),urllib.request.HTTPCookieProcessor(jar),
        urllib.request.HTTPSHandler(context=ssl.create_default_context(cafile=str(cert))))
    wait(proc,lambda:client.open(origin+"/healthz",timeout=2).status==200)
    def enc(value):
        return base64.urlsafe_b64encode(value).decode().rstrip("=")
    csrf = ""
    def api(path, body=None, headers=None):
        request = urllib.request.Request(origin+"/api/pm/v1"+path,
            data=json.dumps(body).encode() if body is not None else None,
            headers={"Content-Type":"application/json","Origin":origin,"X-CSRF-Token":csrf,
                     "Idempotency-Key":str(uuid.uuid4()),**(headers or {})})
        with client.open(request,timeout=10) as response:
            return json.load(response)["data"]
    def session(subject,name):
        nonlocal csrf
        claims = dict(iss=issuer,sub=subject,name=name,aud="member-demo",exp=int(time.time())+86400)
        payload = ".".join(enc(json.dumps(v).encode()) for v in [{"alg":"RS256","kid":"local"},claims])
        signature = subprocess.check_output(["/usr/bin/openssl","dgst","-sha256","-sign",identity],input=payload.encode())
        value = api("/session",{},{"Authorization":"Bearer "+payload+"."+enc(signature)})
        csrf = value["csrf_token"]
        return value["subject"]["id"]

    if not archived:
        run(sql+["member_sample"],(archive/"fixture.sql").read_text())
    reviewer = session("demo-reviewer","项目评审者（样例）")
    if not archive_ready.exists():
        session(sample["owner"],"交付样例作者")
        existing = {(r["resource"],r["capability"]) for r in api("/projects/"+archive_id+"/grants")
                    if r["subject_id"]==reviewer and r["state"]=="active"}
        for resource,cap in [(archive_id,"project.read")]+[(i,"task.read") for i in sample["issues"]]:
            if (resource,cap) not in existing:
                rev = next(p["revision"] for p in api("/projects")["items"] if p["id"]==archive_id)
                api("/grants",dict(project_id=archive_id,subject_id=reviewer,resource=resource,capability=cap,expected_revision=rev))
        session("demo-reviewer","项目评审者（样例）")
        archive_ready.touch()
    marker = state/"member-project"
    if marker.exists():
        project = marker.read_text()
    else:
        directory = api("/projects")
        name = "预约平台 · 协调演示"
        project = next((p["id"] for p in directory["items"] if p["name"]==name),None)
        if not project:
            project = api("/projects",dict(name=name,expected_revision=directory["revision"]))["result_id"]
        def write(path, **fields):
            rev = next(p["revision"] for p in api("/projects")["items"] if p["id"]==project)
            return api(path,dict(expected_revision=rev,**fields))["result_id"]
        endpoint = "/projects/"+project
        issues = {i["title"]:i["id"] for i in api(endpoint+"/issues")["items"]}
        for title in ["预约 API","预约页面"]:
            if title not in issues:
                issues[title] = write(endpoint+"/issues",title=title)
        api_id,page_id = issues["预约 API"],issues["预约页面"]
        write("/issues/"+page_id+"/brief",acceptance="换算且只换算一次",source_refs=[api_id])
        for task,role,unit in [(api_id,"producer","seconds"),(page_id,"consumer","minutes")]:
            view = api("/issues/"+task+"/context")
            if any(r["name"]=="预约时长" and r["scope_id"]==task for r in view["input"]["rule_versions"]):
                continue
            rule = json.dumps(dict(format="coord-fact-v1",kind="wire_unit",object="appointment",field="duration",
                                  domain="reservation",window="v1",role=role,wire_unit=unit),separators=(",",":"))
            ref = write(endpoint+"/rules",name="预约时长",resource=task,text=rule)
            write("/rules/"+ref+"/confirm",candidate_ref=ref)
        staging = marker.with_suffix(".tmp")
        staging.write_text(project)
        staging.replace(marker)
    reviewer_cookie=next(c.value for c in jar if c.name=="__Host-lfp_session")
    newcomer=session("demo-handoff-member","预约页面成员（样例）")
    newcomer_cookie=next(c.value for c in jar if c.name=="__Host-lfp_session")
    ready=state/"newcomer-handoff-initialized"
    if not ready.exists():
        session("demo-reviewer","项目评审者（样例）")
        page=next(i["id"] for i in api("/projects/"+project+"/issues")["items"] if i["title"]=="预约页面")
        for path,fields in [("/issues/"+page+"/participation",dict(subject_id=newcomer,decision="assign")),
                            ("/grants",dict(project_id=project,subject_id=newcomer,resource=page,capability="task.read"))]:
            rev=next(p["revision"] for p in api("/projects")["items"] if p["id"]==project)
            api(path,dict(expected_revision=rev,**fields))
        ready.touch()
    # Both demonstration identities are issued by this launcher. Bind the returned subject IDs
    # to the seeded employee accounts explicitly, including when their display names change.
    project, reviewer, newcomer = map(lambda value: str(uuid.UUID(value)), (project, reviewer, newcomer))
    run(sql+["loopforge"], """
      CREATE TABLE IF NOT EXISTS demo_member_identity_links(
        subject_id CHAR(36) PRIMARY KEY, user_id BIGINT NOT NULL UNIQUE, FOREIGN KEY(user_id) REFERENCES users(id));
      CREATE TABLE IF NOT EXISTS demo_member_project_links(member_project CHAR(36) PRIMARY KEY, platform_project VARCHAR(64) NOT NULL);
      INSERT IGNORE INTO demo_member_identity_links SELECT '%s',id FROM users WHERE login_name='demo-zhou';
      INSERT IGNORE INTO demo_member_identity_links SELECT '%s',id FROM users WHERE login_name='demo-lin';
      INSERT IGNORE INTO demo_member_project_links VALUES('%s','demo-booking');
      CREATE OR REPLACE ALGORITHM=TEMPTABLE VIEW member_access_report AS
        SELECT e.id,e.source,e.project_id,e.actor,e.member,e.capability,e.prior,e.subsequent,e.tasks,e.operation,e.revision,e.at,
               t.binding_id,t.expires_at,p.platform_project AS company_project,CAST(m.user_id AS CHAR) AS company_member,CAST(a.user_id AS CHAR) AS company_actor
        FROM member_sample.project_access_events e
        LEFT JOIN member_sample.pm_grant_terms t ON t.event_id=e.id
        LEFT JOIN demo_member_project_links p ON p.member_project=e.project_id
        LEFT JOIN demo_member_identity_links m ON m.subject_id=e.member
        LEFT JOIN demo_member_identity_links a ON a.subject_id=e.actor
        WHERE e.source='member';
    """ % (reviewer,newcomer,project))
    pin = hashlib.sha256(ssl.PEM_cert_to_DER_cert(cert.read_text())).hexdigest()
    entry = dict(origin=origin,project=project,cookie=reviewer_cookie,newcomerCookie=newcomer_cookie,certificateSHA256=pin,archiveProject=archive_id)
    if delivery_records:
        bundle = delivery_records[0]["bundle"]
        manifest = json.loads((archive/"registry"/"manifests"/bundle).read_text())
        if manifest["components"]["project"] == archive_id:
            entry.update(archiveBundle=bundle, archiveDecision=manifest["components"]["decision"])
    return entry,proc
