"""Fixed booking walkthrough, available only inside the conversation demo bundle."""
import concurrent.futures
import http.server
import json
import socketserver
import ssl
import subprocess
import threading
import time
import traceback
import urllib.error
import urllib.request
import uuid


class TourError(Exception):
    pass


def check(ok, message):
    if not ok:
        raise TourError(message)


class API:
    def __init__(self, origin, cert, headers, prefix=""):
        self.origin, self.prefix, self.headers = origin, prefix, headers
        self.client = urllib.request.build_opener(urllib.request.ProxyHandler({}),
            urllib.request.HTTPSHandler(context=ssl.create_default_context(cafile=str(cert))))

    def __call__(self, path, body=None, **headers):
        req = urllib.request.Request(self.origin+self.prefix+path,
            data=None if body is None else json.dumps(body).encode(),
            headers={"Origin":self.origin, "Content-Type":"application/json", **self.headers, **headers})
        with self.client.open(req, timeout=6) as response:
            data = json.load(response)
            return data["data"] if self.prefix else data


class BookingTour:
    def __init__(self, state, launch, cert, sql, env):
        self.file = state/"booking-tour.json"
        self.data = json.loads(self.file.read_text()) if self.file.exists() else {}
        self.boot = str(uuid.uuid4())
        member = launch["member"]
        self.project = member["project"]
        self.base = "/projects/"+self.project
        self.people = {}
        self.subjects = {}
        for role, key in (("lead","cookie"),("member","newcomerCookie")):
            client = API(member["origin"], cert, {"Cookie":"__Host-lfp_session="+member[key]}, "/api/pm/v1")
            me = client("/me")
            client.headers["X-CSRF-Token"] = me["csrf_token"]
            self.people[role] = client
            self.subjects[role] = me["subject"]["id"]
        self.member = self.people["member"]
        self.lead = self.people["lead"]
        self.platform = API(launch["origin"], cert, {"Cookie":"agentflow_user="+launch["adminCookie"]})
        self.runner = API(launch["origin"], cert, {})
        self.sql, self.env = sql, env
        self.pool = concurrent.futures.ThreadPoolExecutor(max_workers=2)
        self.release = threading.Event()
        self.stopping = threading.Event()
        self.jobs = []
        self.queue_path = "/api/runners/tasks"
        if not self.data:
            self.fresh()

    def save(self):
        temp = self.file.with_suffix(".tmp")
        temp.write_text(json.dumps(self.data))
        temp.replace(self.file)

    def fresh(self):
        self.data = {"run":str(uuid.uuid4()),"phase":"new","ops":{},"tasks":[]}
        self.save()

    def mutation(self, label, path, body, role="lead"):
        op = self.data["ops"].get(label)
        if op is None:
            project = next(p for p in self.lead("/projects")["items"] if p["id"]==self.project)
            op = {"key":str(uuid.uuid4()), "body":dict(expected_revision=project["revision"], **body)}
            self.data["ops"][label] = op
            self.save()
        if "result" not in op:
            try:
                op["result"] = self.people[role](path,op["body"],**{"Idempotency-Key":op["key"]})
            except urllib.error.HTTPError as err:
                if err.code == 409:
                    del self.data["ops"][label]
                    self.save()
                raise
            self.save()
        return op["result"]

    def grant(self, resource, label):
        return self.mutation(label, "/grants", dict(project_id=self.project,subject_id=self.subjects["member"],
            resource=resource,capability="task.read"))["result_id"]

    def rule(self, issue, name, text, label):
        rid = self.mutation(label+"-rule",self.base+"/rules",dict(name=name,text=text,resource=issue))["result_id"]
        self.mutation(label+"-confirm","/rules/"+rid+"/confirm",dict(candidate_ref=rid))
        return rid

    def handoff(self):
        existing = {i["title"]:i["id"] for i in self.lead(self.base+"/issues")["items"]}
        for field, title in (("source","预约接口复核"),("page","预约页面复核")):
            self.data[field] = existing.get(title) or self.mutation(field,self.base+"/issues",dict(title=title))["result_id"]
        page,source = self.data["page"],self.data["source"]
        self.mutation("assign","/issues/"+page+"/participation",dict(subject_id=self.subjects["member"],decision="assign"))
        self.grant(page,"page-read")
        self.data["grant"] = self.grant(source,"source-read")
        self.mutation("brief","/issues/"+page+"/brief",dict(acceptance="打开接口依据，核对 180 秒在页面显示为 3 分钟。",source_refs=[source]))
        self.rule(source, "交付契约", "接口返回 duration，单位为秒。","contract")
        self.rule(page, "时长验收", "核对 180 秒的预约。","old")
        brief = self.member("/issues/"+page+"/handoff-brief")["input"]
        check(any(s["issue_id"]==source for s in brief["source_refs"]), "新成员未读到依赖")
        self.data["phase"] = "handoff"
        self.save()

    def reminder(self):
        context = str(uuid.UUID(self.data["baseline"]))
        recipient = str(uuid.UUID(self.subjects["member"]))
        rule = str(uuid.UUID(self.data["changedRule"]))
        query = ("SELECT id,state,IF(delivered_at IS NULL,0,1) FROM pm_member_reminders "
            "WHERE context_id='%s' AND recipient='%s' AND new_ref='%s'" % (context,recipient,rule))
        return subprocess.check_output(self.sql+["member_sample","-BN","-e",query],env=self.env,text=True).strip().split("\t")

    def revoke(self):
        page = self.data["page"]
        self.mutation("policy",self.base+"/reminder-policy",dict(kind="stale_baseline",decision="enable",text="在预约样例复核基线提醒和两侧阅读权"))
        self.data["baseline"] = self.mutation("baseline","/issues/"+page+"/contexts",{},role="member")["result_id"]
        self.data["changedRule"] = self.rule(page,"时长验收","核对 180 秒和 300 秒两笔预约。","change")
        if "reminder" not in self.data:
            row = self.reminder()
            check(len(row)==3 and row[1:]==["queued","0"], "未找到等待投递的本轮提醒")
            self.data["reminder"] = row[0]
            self.save()
        op = self.mutation("revoke","/grants/"+self.data["grant"]+"/revoke",{})
        self.data["operation"] = op["id"]
        inbox = self.member(self.base+"/reminders/sync",{},**{"Idempotency-Key":str(uuid.uuid4())})
        check(all(i["id"]!=self.data["reminder"] for i in inbox["items"]), "收件箱仍含撤权提醒")
        check(self.reminder()==[self.data["reminder"],"withdrawn","0"],"未核实投递前拦截")
        for path in (self.base+"/reminders/"+self.data["reminder"], "/issues/"+self.data["source"]+"/handoff-brief"):
            try:
                self.member(path)
            except urllib.error.HTTPError as err:
                if err.code==404:
                    continue
                raise
            raise TourError("成员仍可读取旧入口")
        self.data["phase"] = "revoked"
        self.save()

    def runner_login(self):
        if self.runner.headers:
            return
        bind = self.platform("/api/runners/bind-codes",{})
        result = self.runner("/api/runners/register",dict(runnerId=self.data.get("runnerId",""),name="预约双任务验收",
            os="darwin",maxConcurrency=2,runtimes=[dict(provider="booking-check",status="online")]),
            **{"X-Bootstrap-Token":bind["code"]})
        self.data["runnerId"] = result["runnerId"]
        self.runner.headers["Authorization"] = "Bearer "+result["sessionToken"]
        self.save()

    def add_task(self, index):
        titles = ["预约 API 契约测试","预约页面换算测试","预约组合复验"]
        prompt = titles[index]+" · "+self.data["run"]
        existing = next((t for t in self.platform(self.queue_path)
                         if t["prompt"]==prompt and t["runnerId"]==self.data["runnerId"]),None)
        task = existing or self.platform(self.queue_path,dict(prompt=prompt,runnerId=self.data["runnerId"],
            provider="booking-"+self.data["run"]))
        if task["id"] not in self.data["tasks"]:
            self.data["tasks"].append(task["id"])
            self.save()

    def get_task(self, task):
        if self.runner.headers:
            return self.runner(self.queue_path+"/"+task)
        return next(t for t in self.platform(self.queue_path) if t["id"]==task)

    def worker(self, task, index):
        # Run two fixed checks locally. Hold the successful results at the review
        # barrier so the presentation can inspect both occupied worker slots.
        root = self.queue_path+"/"+task
        try:
            if index==0:
                check(json.loads('{"duration":180}')["duration"]==180,"接口契约验证失败")
                result = "duration = 180 秒"
            else:
                check([n/60 for n in (180,300)]==[3,5],"页面换算验证失败")
                result = "180 秒为 3 分钟，300 秒为 5 分钟"
            self.runner(root+"/start",{})
            while not self.release.wait(8):
                self.runner(root+"/lease/renew",{})
            if not self.stopping.is_set():
                self.runner(root+"/complete",dict(status="success",exitCode=0,result=result))
        except Exception:
            if not self.stopping.is_set():
                raise

    def start_workers(self):
        self.runner_login()
        for i in range(2):
            self.add_task(i)
        if not self.jobs:
            self.release.clear()
            for i, task in enumerate(self.data["tasks"][:2]):
                row = self.get_task(task)
                if row["status"]=="queued":
                    claimed = self.runner("/api/runners/tasks/claim",dict(availableRuntimes=["booking-"+self.data["run"]],
                        capacity=2-i,noWait=True))
                    check(claimed.get("task",{}).get("id")==task,"本地执行位未领取对应任务")
                else:
                    check(row["status"] in ("leased","running"),"当前队列已结束，请重播")
                self.jobs.append(self.pool.submit(self.worker,task,i))
        for _ in range(80):
            for job in self.jobs:
                if job.done(): job.result()
            if all(self.get_task(t)["status"]=="running" for t in self.data["tasks"][:2]):
                return
            time.sleep(.05)
        raise TourError("两个执行位尚未就绪")

    def cancel(self):
        task = self.data["tasks"][2]
        row = self.get_task(task)
        if row["status"]!="canceled":
            check(row["status"]=="queued" and not row.get("startedAt"),"第三项已经开始")
            self.platform(self.queue_path+"/"+task+"/cancel",{})
        row = self.get_task(task)
        check(row["status"]=="canceled" and row.get("attempt",0)==0 and not row.get("startedAt"),"取消结果待核实")
        self.data["cancelAt"] = row["completedAt"]
        self.release.set()
        for job in self.jobs: job.result(timeout=6)
        self.jobs = []
        self.data["phase"] = "canceled"
        self.save()

    def snapshot(self):
        d = self.data
        out = {key:d[key] for key in ("run","phase","operation","cancelAt") if key in d}
        if d["phase"]=="handoff":
            brief = self.member("/issues/"+d["page"]+"/handoff-brief")["input"]
            out["handoff"] = dict(issue=d["page"],goal=brief["goal"],acceptance=brief["acceptance"],
                sources=[s["title"] for s in brief["source_refs"]])
        if d.get("operation"):
            out["blocked"] = self.reminder()==[d["reminder"],"withdrawn","0"]
        out["tasks"] = []
        for task in d["tasks"]:
            row = self.get_task(task)
            out["tasks"].append({k:row[k] for k in ("id","status","attempt","startedAt","completedAt","result") if k in row})
        out["verifiedThisLaunch"] = d.get("verifiedBoot")==self.boot
        out["newProcess"] = bool(d.get("oldBoot") and d["oldBoot"]!=self.boot)
        return out

    def dispatch(self, action):
        p = self.data["phase"]
        order = ["new","handoff","revoked","running","queued","canceled","reopening","verified"]
        required = {"handoff":"new","revoke":"handoff","running":"revoked","enqueue":"running",
                    "cancel":"queued","reopen":"canceled","verify":"reopening"}
        if action in required:
            check(order.index(p)>=order.index(required[action]), "请先完成前一步")
        if action=="reset":
            if len(self.data["tasks"])>=2 and p in ("running","queued"):
                self.start_workers()
                if len(self.data["tasks"])==3:
                    self.cancel()
                else:
                    self.release.set()
                    for job in self.jobs: job.result(timeout=6)
                    self.jobs=[]
            if self.data.get("grant") and not self.data.get("operation"):
                self.mutation("reset-grant","/grants/"+self.data["grant"]+"/revoke",{})
            runner = self.data.get("runnerId")
            self.fresh()
            if runner:
                self.data["runnerId"]=runner
                self.save()
        elif action=="handoff" and p=="new":
            self.handoff()
        elif action=="revoke" and p=="handoff":
            self.revoke()
        elif action=="running" and p=="revoked":
            self.start_workers()
            self.data["phase"]="running"
            self.save()
        elif action=="enqueue" and p=="running":
            self.start_workers()
            self.add_task(2)
            check(self.get_task(self.data["tasks"][2])["status"]=="queued","第三项未排队")
            self.data["phase"]="queued"
            self.save()
        elif action=="cancel" and p=="queued":
            if self.get_task(self.data["tasks"][2])["status"]!="canceled":
                self.start_workers()
            self.cancel()
        elif action=="reopen" and p=="canceled":
            self.data.update(oldBoot=self.boot, phase="reopening")
            self.save()
        elif action=="verify" and p=="reopening":
            snap=self.snapshot()
            last=snap["tasks"][2]
            check(snap["newProcess"] and last["status"]=="canceled" and not last.get("startedAt")
                  and last["completedAt"]==self.data["cancelAt"],"请重开演示客户端，再核对取消记录")
            self.data.update(phase="verified",verifiedBoot=self.boot)
            self.save()
        return self.snapshot()

    def close(self):
        self.stopping.set()
        self.release.set()
        self.pool.shutdown(wait=True)


def serve(path, state, launch, cert, sql, env, stack, log):
    tour = BookingTour(state, launch, cert, sql, env)
    stack.callback(tour.close)
    class Handler(http.server.BaseHTTPRequestHandler):
        def handle_action(self):
            try:
                value=tour.dispatch(self.path.lstrip("/"))
                status=200
            except Exception as err:
                log.write(traceback.format_exc().encode())
                status=409
                value={"error":str(err) if isinstance(err,TourError) else "样例服务未完成此步，可重试。"}
            data=json.dumps(value,ensure_ascii=False).encode()
            self.send_response(status)
            self.send_header("Content-Type","application/json")
            self.send_header("Content-Length",str(len(data)))
            self.end_headers()
            self.wfile.write(data)
        do_GET=do_POST=handle_action
        def log_message(self,*args): pass
    server=socketserver.UnixStreamServer(str(path),Handler)
    thread=threading.Thread(target=server.serve_forever,daemon=True)
    thread.start()
    stack.callback(server.server_close)
    stack.callback(server.shutdown)
