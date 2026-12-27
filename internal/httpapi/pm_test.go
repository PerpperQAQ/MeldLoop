package httpapi

import (
	"bufio"
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"agentflow/internal/authorization"
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"github.com/gin-gonic/gin"
	mysqlDriver "github.com/go-sql-driver/mysql"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

var pmTestOnce sync.Once
var pmTestStore *repo.Store
var pmTestError error

func pmMySQL(t *testing.T) *repo.Store {
	t.Helper()
	pmTestOnce.Do(func() {
		dsn := os.Getenv("LFP_TEST_MYSQL_DSN")
		c, e := mysqlDriver.ParseDSN(dsn)
		if e != nil || c.DBName != "lfp01_test" || c.Addr != "127.0.0.1:19315" {
			pmTestError = errors.New("LFP_TEST_MYSQL_DSN must name dedicated lfp01_test on 127.0.0.1:19315; missing infrastructure is a failure")
			return
		}
		pmTestStore, pmTestError = repo.Open(dsn)
		if pmTestError != nil {
			return
		}
		for _, migration := range []string{"029_pm_identity.sql", "030_pm_task_context.sql", "031_pm_coordination_checks.sql", "032_pm_member_reminders.sql", "033_pm_impact_decisions.sql", "034_pm_fixed_reviews.sql", "039_project_access_events.sql", "040_pm_task_participations.sql", "042_pm_grant_terms.sql"} {
			b, e := os.ReadFile("../../migrations/" + migration)
			if e != nil {
				pmTestError = e
				return
			}
			for _, sql := range strings.Split(string(b), ";") {
				if strings.TrimSpace(sql) != "" {
					if e := pmTestStore.DB.Exec(sql).Error; e != nil {
						pmTestError = e
						return
					}
				}
			}
		}
		pmTestStore.DB = lfpInstallAuthorityDiagnostics(t, pmTestStore.DB)
	})
	if pmTestError != nil {
		t.Fatal(pmTestError)
	}
	return pmTestStore
}

type pmActor struct {
	id, token, csrf string
	client          *http.Client
}
type pmFixture struct {
	t              *testing.T
	s              *repo.Store
	server         *httptest.Server
	router         *gin.Engine
	key            *rsa.PrivateKey
	config         PMConfig
	actors         map[string]*pmActor
	project, issue string
}

func newPMFixture(t *testing.T) *pmFixture {
	t.Helper()
	s := pmMySQL(t)
	key, e := rsa.GenerateKey(rand.Reader, 2048)
	if e != nil {
		t.Fatal(e)
	}
	issuer := "https://fixture.test/" + uuid.NewString()
	slots := map[string]repo.PMCredentialSlot{"A-slot": {IdentityHash: authorization.Key(issuer, "A"), Reference: "fixture-credential:never-exposed"}}
	config := PMConfig{Verifier: authorization.Verifier{Issuer: issuer, Audience: "lfp01", Keys: map[string]*rsa.PublicKey{"fixture": &key.PublicKey}}, Origin: "https://fixture.test", SessionSecret: bytes.Repeat([]byte{0x72}, 32), CredentialSlots: slots}
	gin.SetMode(gin.TestMode)
	router, e := NewPM(s, config)
	if e != nil {
		t.Fatal(e)
	}
	server := httptest.NewTLSServer(router)
	t.Cleanup(server.Close)
	f := &pmFixture{t: t, s: s, server: server, router: router, key: key, config: config, actors: map[string]*pmActor{}}
	for _, name := range []string{"A", "B", "C", "M"} {
		token := f.sign(name, nil)
		jar, _ := cookiejar.New(nil)
		baseClient := *server.Client()
		client := &baseClient
		client.Jar = jar
		req, _ := http.NewRequest("POST", server.URL+"/api/pm/v1/session", nil)
		req.Header.Set("Origin", config.Origin)
		req.Header.Set("Authorization", "Bearer "+token)
		response, e := client.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		b, _ := io.ReadAll(response.Body)
		response.Body.Close()
		if response.StatusCode != 200 {
			t.Fatalf("session %s: %d %s", name, response.StatusCode, b)
		}
		for _, cookie := range response.Cookies() {
			if cookie.Name == "__Host-lfp_session" && (!cookie.Secure || !cookie.HttpOnly || cookie.Domain != "" || cookie.Path != "/") {
				t.Fatal("unsafe cookie")
			}
		}
		var result struct {
			Data struct {
				Subject domain.PMSubject `json:"subject"`
				CSRF    string           `json:"csrf_token"`
			} `json:"data"`
		}
		if json.Unmarshal(b, &result) != nil {
			t.Fatal("invalid session response")
		}
		f.actors[name] = &pmActor{result.Data.Subject.ID, token, result.Data.CSRF, client}
	}
	op := f.mutation("A", "/projects", map[string]any{"name": "LFP01 " + t.Name(), "expected_revision": f.directoryRevision("workspace")}, 200, "")
	f.project = op.ResultID
	op = f.mutation("A", "/projects/"+f.project+"/issues", map[string]any{"title": "Private design task", "output": "PUBLIC-RESULT"}, 200, "")
	f.issue = op.ResultID
	// Existing private history is a persisted source fixture, never a route that
	// accepts unauthenticated history or executes a provider.
	p, e := s.PMRepo.IssueScope(f.issue)
	if e != nil {
		t.Fatal(e)
	}
	payload, _ := json.Marshal(domain.AssistantSession{ID: p.SessionID, IssueID: f.issue, ProjectID: f.project, Messages: []domain.AssistantMessage{{Role: "user", Content: "PRIVATE-HISTORY-SENTINEL"}, {Role: "assistant", Content: "older complete response"}}})
	if e := s.DB.Table("assistant_sessions").Where("id = ?", p.SessionID).Update("payload", payload).Error; e != nil {
		t.Fatal(e)
	}
	return f
}
func (f *pmFixture) sign(name string, mutate func(map[string]any)) string {
	h, _ := json.Marshal(map[string]any{"alg": "RS256", "kid": "fixture"})
	c := map[string]any{"iss": f.config.Verifier.Issuer, "sub": name, "aud": "lfp01", "exp": time.Now().Add(time.Hour).Unix(), "nbf": time.Now().Add(-time.Minute).Unix(), "name": name}
	if mutate != nil {
		mutate(c)
	}
	b, _ := json.Marshal(c)
	p := base64.RawURLEncoding.EncodeToString(h) + "." + base64.RawURLEncoding.EncodeToString(b)
	sum := sha256.Sum256([]byte(p))
	sig, e := rsa.SignPKCS1v15(rand.Reader, f.key, crypto.SHA256, sum[:])
	if e != nil {
		f.t.Fatal(e)
	}
	return p + "." + base64.RawURLEncoding.EncodeToString(sig)
}
func (f *pmFixture) request(actor, method, path string, body any, headers map[string]string) (int, []byte) {
	f.t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, f.server.URL+path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", f.config.Origin)
	client := f.server.Client()
	if a := f.actors[actor]; a != nil {
		client = a.client
		req.Header.Set("X-CSRF-Token", a.csrf)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, e := client.Do(req)
	if e != nil {
		f.t.Fatal(e)
	}
	defer resp.Body.Close()
	data, e := io.ReadAll(resp.Body)
	if e != nil {
		f.t.Fatal(e)
	}
	return resp.StatusCode, data
}
func (f *pmFixture) revision() uint64 {
	f.t.Helper()
	var p domain.PMProject
	if e := f.s.DB.First(&p, "project_id = ?", f.project).Error; e != nil {
		f.t.Fatal(e)
	}
	return p.Revision
}
func (f *pmFixture) mutation(actor, path string, body map[string]any, status int, key string) domain.PMOperation {
	f.t.Helper()
	if _, ok := body["expected_revision"]; !ok {
		body["expected_revision"] = f.revision()
	}
	if key == "" {
		key = uuid.NewString()
	}
	code, b := f.request(actor, "POST", "/api/pm/v1"+path, body, map[string]string{"Idempotency-Key": key})
	if code != status {
		f.t.Fatalf("%s %s: got %d want %d: %s", actor, path, code, status, b)
	}
	var r struct {
		Data domain.PMOperation `json:"data"`
	}
	json.Unmarshal(b, &r)
	return r.Data
}
func (f *pmFixture) grant(actor, subject, resource, cap string) domain.PMOperation {
	return f.mutation(actor, "/grants", map[string]any{"project_id": f.project, "subject_id": f.actors[subject].id, "resource": resource, "capability": cap}, 200, "")
}
func (f *pmFixture) get(actor, path string, status int) []byte {
	f.t.Helper()
	code, b := f.request(actor, "GET", "/api/pm/v1"+path, nil, nil)
	if code != status {
		f.t.Fatalf("%s GET %s: got %d want %d: %s", actor, path, code, status, b)
	}
	return b
}
func (f *pmFixture) connection() string {
	return f.mutation("A", "/connections", map[string]any{"project_id": f.project, "name": "A private connection", "kind": "personal", "credential_slot": "A-slot", "expected_revision": f.directoryRevision("connections:" + f.actors["A"].id)}, 200, "").ResultID
}

func TestLFP01Identity(t *testing.T) {
	f := newPMFixture(t)
	if f.actors["A"].id == f.actors["B"].id {
		t.Fatal("shared identity")
	}
	f.get("", "/projects", 401)
	code, _ := f.request("", "GET", "/api/pm/v1/me", nil, map[string]string{"X-Actor": "A", "Cf-Access-Authenticated-User-Email": "A@example.test"})
	if code != 401 {
		t.Fatal("forged proxy identity accepted")
	}
	code, b := f.request("C", "GET", "/api/pm/v1/me", nil, map[string]string{"X-Actor": f.actors["A"].id})
	if code != 200 || !bytes.Contains(b, []byte(f.actors["C"].id)) {
		t.Fatal("actor header changed subject")
	}
	for _, tc := range []struct {
		name   string
		change func(map[string]any)
	}{{"expired", func(c map[string]any) { c["exp"] = time.Now().Add(-time.Second).Unix() }}, {"nbf", func(c map[string]any) { c["nbf"] = time.Now().Add(time.Hour).Unix() }}, {"issuer", func(c map[string]any) { c["iss"] = "bad" }}, {"audience", func(c map[string]any) { c["aud"] = "bad" }}} {
		t.Run(tc.name, func(t *testing.T) {
			code, _ := f.request("", "POST", "/api/pm/v1/session", nil, map[string]string{"Authorization": "Bearer " + f.sign("A", tc.change)})
			if code != 401 {
				t.Fatalf("invalid assertion got %d", code)
			}
		})
	}
	for _, headers := range []map[string]string{{"Origin": "https://evil.test", "Idempotency-Key": uuid.NewString()}, {"X-CSRF-Token": "wrong", "Idempotency-Key": uuid.NewString()}} {
		code, _ := f.request("A", "POST", "/api/pm/v1/projects", map[string]any{"name": "forbidden", "expected_revision": 0}, headers)
		if code != 403 {
			t.Fatalf("csrf/origin got %d", code)
		}
	}
	f.mutation("A", "/projects", map[string]any{"name": "forged body", "actor": f.actors["C"].id, "expected_revision": 0}, 422, "")
}
func TestLFP01HistoryGrant(t *testing.T) {
	f := newPMFixture(t)
	f.grant("A", "B", f.issue, "task.read")
	f.grant("A", "C", f.issue, "task.read")
	for _, cap := range []string{"project.read", "task.create", "member.manage"} {
		f.grant("A", "M", f.project, cap)
	}
	for _, actor := range []string{"B", "C", "M"} {
		b := f.get(actor, "/issues/"+f.issue+"/history", 403)
		if bytes.Contains(b, []byte("PRIVATE-HISTORY")) {
			t.Fatal("history leak")
		}
	}
	b := f.get("C", "/issues/"+f.issue, 200)
	if !bytes.Contains(b, []byte("PUBLIC-RESULT")) || bytes.Contains(b, []byte("PRIVATE-HISTORY")) {
		t.Fatal("result scope wrong")
	}
	f.mutation("M", "/grants", map[string]any{"project_id": f.project, "subject_id": f.actors["M"].id, "resource": f.issue, "capability": "history.read"}, 403, "")
	f.mutation("B", "/issues/"+f.issue+"/history-requests", map[string]any{"acknowledge_full_history": false}, 422, "")
	request := f.mutation("B", "/issues/"+f.issue+"/history-requests", map[string]any{"acknowledge_full_history": true}, 200, "")
	duplicate := f.mutation("B", "/issues/"+f.issue+"/history-requests", map[string]any{"acknowledge_full_history": true}, 200, "")
	if duplicate.ResultID != request.ResultID {
		t.Fatal("pending request not deduplicated")
	}
	f.mutation("B", "/history-requests/"+request.ResultID+"/decisions", map[string]any{"decision": "approved"}, 403, "")
	f.mutation("A", "/history-requests/"+request.ResultID+"/decisions", map[string]any{"decision": "approved"}, 200, "")
	b = f.get("B", "/issues/"+f.issue+"/history", 200)
	if !bytes.Contains(b, []byte("PRIVATE-HISTORY-SENTINEL")) || !bytes.Contains(b, []byte("older complete response")) {
		t.Fatal("not complete history")
	}
	caps := f.get("B", "/me/capabilities?issue_id="+f.issue, 200)
	if bytes.Contains(caps, []byte(`"task.execute"`)) {
		t.Fatal("history approval granted execution")
	}
}
func TestLFP01AllEntrypoints(t *testing.T) {
	f := newPMFixture(t)
	f.grant("A", "C", f.issue, "task.read")
	other := f.mutation("A", "/projects/"+f.project+"/issues", map[string]any{"title": "HIDDEN-ISSUE", "output": "HIDDEN-RESULT"}, 200, "")
	f.get("C", "/issues/"+other.ResultID, 404)
	for _, suffix := range []string{"issues", "search", "export"} {
		b := f.get("C", "/projects/"+f.project+"/"+suffix, 200)
		if bytes.Contains(b, []byte("HIDDEN-")) || bytes.Contains(b, []byte("PRIVATE-HISTORY")) || !bytes.Contains(b, []byte(`"count":1`)) {
			t.Fatalf("%s leaked or counted hidden data: %s", suffix, b)
		}
	}
	// Every actually installed route must have a reviewed identity classification.
	expected := map[string]bool{"GET /healthz": true, "GET /favicon.ico": true, "GET /pm/": true, "GET /chatbot/assets/*filepath": true, "POST /api/pm/v1/session": true}
	manifestBytes, err := os.ReadFile("../../docs/loopforge-v2/pm-route-policy.json")
	if err != nil {
		t.Fatal(err)
	}
	var manifest []struct {
		Method string `json:"method"`
		Path   string `json:"path"`
		Policy string `json:"policy"`
	}
	if json.Unmarshal(manifestBytes, &manifest) != nil {
		t.Fatal("invalid route manifest")
	}
	reviewed := map[string]string{}
	for _, x := range manifest {
		reviewed[x.Method+" "+x.Path] = x.Policy
	}
	if len(reviewed) != len(f.router.Routes()) {
		t.Fatal("runtime route inventory differs from reviewed manifest")
	}
	for _, route := range f.router.Routes() {
		key := route.Method + " " + route.Path
		if reviewed[key] == "" {
			t.Fatalf("unreviewed runtime route: %s", key)
		}
		if strings.HasPrefix(route.Path, "/api/pm/v1/") && route.Path != "/api/pm/v1/session" {
			code, _ := f.request("", route.Method, strings.NewReplacer(":project", f.project, ":issue", f.issue, ":operation", "missing", ":request", "missing", ":grant", "missing", ":connection", "missing").Replace(route.Path), nil, nil)
			if code != 401 {
				t.Fatalf("route missing identity: %s = %d", key, code)
			}
		} else if !expected[key] {
			t.Fatalf("unclassified route %s", key)
		}
	}
	// Frozen legacy inventory is copied without changing the source baseline.
	file, e := os.Open("../../docs/loopforge-v2/legacy-http-routes.csv")
	if e != nil {
		t.Fatal(e)
	}
	defer file.Close()
	records, e := csv.NewReader(file).ReadAll()
	if e != nil {
		t.Fatal(e)
	}
	count := 0
	for _, row := range records[1:] {
		method, path := row[0], row[1]
		if !strings.HasPrefix(path, "/") {
			continue
		}
		parts := strings.Split(path, "/")
		for i, s := range parts {
			if strings.HasPrefix(s, ":") || strings.HasPrefix(s, "*") {
				parts[i] = "fixture"
			}
		}
		path = strings.Join(parts, "/")
		code, b := f.request("C", method, path, nil, nil)
		if code != 404 || !bytes.Contains(b, []byte("ENTRYPOINT_DISABLED")) {
			t.Fatalf("legacy route accessible %s %s: %d %s", method, path, code, b)
		}
		count++
	}
	if count < 400 {
		t.Fatalf("route inventory unexpectedly small: %d", count)
	}
	t.Logf("legacy routes refused: %d; installed routes: %d", count, len(f.router.Routes()))
	for _, path := range []string{"/mcp", "/worker/run", "/internal/execute", "/api/pm/v1/issues/" + f.issue + "/attachments/a", "/api/pm/v1/issues/" + f.issue + "/preview", "/api/assistant/sessions/x/tool", "/api/pm/v1/schedules"} {
		code, _ := f.request("C", "POST", path, nil, nil)
		if code != 404 {
			t.Fatalf("disabled entrypoint %s=%d", path, code)
		}
	}
}
func TestLFP01OwnerReauthorizesPersonalConnection(t *testing.T) {
	f := newPMFixture(t)
	id := f.connection()
	path := "/connections/" + id
	f.grant("A", "B", f.project, "project.read")
	f.grant("A", "B", f.project, "connection.manage")
	f.mutation("A", path+"/grants", map[string]any{"subject_id": f.actors["B"].id, "purpose": "execution"}, 200, "")
	f.mutation("A", path+"/revoke", map[string]any{}, 200, "")
	f.mutation("B", path+"/reauthorize", map[string]any{"credential_slot": "A-slot"}, 403, "")
	f.mutation("A", path+"/reauthorize", map[string]any{"credential_slot": "missing"}, 422, "")
	key := uuid.NewString()
	body := map[string]any{"credential_slot": "A-slot"}
	op := f.mutation("A", path+"/reauthorize", body, 200, key)
	if replay := f.mutation("A", path+"/reauthorize", body, 200, key); op.ID != replay.ID || op.ResultID != id {
		t.Fatal("renewal must preserve connection and operation identity")
	}
	if _, err := f.s.PMRepo.ResolveConnection(f.actors["A"].id, id, "execution", f.project); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.PMRepo.ResolveConnection(f.actors["B"].id, id, "execution", f.project); err == nil {
		t.Fatal("prior delegate retained use")
	}
	f.mutation("A", path+"/reauthorize", map[string]any{"credential_slot": "A-slot"}, 409, "")
}
func TestLFP01Revocation(t *testing.T) {
	f := newPMFixture(t)
	read := f.grant("A", "B", f.issue, "task.read")
	comment := f.grant("A", "B", f.issue, "comment.write")
	execution := f.grant("A", "B", f.issue, "task.execute")
	connection := f.connection()
	f.mutation("A", "/connections/"+connection+"/grants", map[string]any{"subject_id": f.actors["B"].id, "purpose": "execution"}, 200, "")
	before := map[string]any{"text": "single durable comment", "expected_revision": f.revision()}
	key := uuid.NewString()
	op := f.mutation("B", "/issues/"+f.issue+"/comments", before, 200, key)
	expected := f.revision()
	intent, e := f.s.PMRepo.Mutate(f.actors["B"].id, "execution.prepare", f.issue, uuid.NewString(), repo.PMMutation{ExpectedRevision: &expected, ConnectionID: connection}, nil)
	if e != nil {
		t.Fatal(e)
	}
	a, e := f.s.PMRepo.Admission(intent.ResultID)
	if e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", f.server.URL+"/api/pm/v1/issues/"+f.issue+"/events", nil)
	resp, e := f.actors["B"].client.Do(req)
	if e != nil {
		t.Fatal(e)
	}
	defer resp.Body.Close()
	scanner := bufio.NewScanner(resp.Body)
	if !scanner.Scan() {
		t.Fatal("missing SSE initial event")
	}
	t0 := time.Now()
	f.mutation("A", "/grants/"+execution.ResultID+"/revoke", map[string]any{}, 200, "")
	if _, e = f.s.PMRepo.Admission(intent.ResultID); e == nil {
		t.Fatal("old queued ticket survived revoke")
	}
	record, _ := f.s.PMRepo.AdmissionRecord(a.ID)
	if record.State != "cancelled" {
		t.Fatal("queue not cancelled")
	}
	invalidated := false
	for scanner.Scan() {
		if scanner.Text() == "event: access_changed" {
			invalidated = true
			break
		}
	}
	if !invalidated {
		t.Fatal("SSE not invalidated")
	}
	t.Logf("revocation to SSE invalidation: %s", time.Since(t0))
	code, _ := f.request("B", "GET", "/api/pm/v1/issues/"+f.issue+"/events", nil, map[string]string{"Last-Event-ID": fmt.Sprint(a.AuthRevision)})
	if code != 409 {
		t.Fatalf("old cursor got %d", code)
	}
	f.mutation("A", "/grants/"+comment.ResultID+"/revoke", map[string]any{}, 200, "")
	f.mutation("B", "/issues/"+f.issue+"/comments", before, 403, key)
	f.get("B", "/operations/"+op.ID, 403)
	f.mutation("A", "/grants/"+read.ResultID+"/revoke", map[string]any{}, 200, "")
	f.get("B", "/issues/"+f.issue, 404)
	// A running intent becomes stop_requested, never terminated without runtime
	// evidence. LFP-02 provides the real process/10-second write observation.
	f.grant("A", "B", f.issue, "task.execute")
	expected = f.revision()
	intent, e = f.s.PMRepo.Mutate(f.actors["B"].id, "execution.prepare", f.issue, uuid.NewString(), repo.PMMutation{ExpectedRevision: &expected, ConnectionID: connection}, nil)
	if e != nil {
		t.Fatal(e)
	}
	if e = f.s.PMRepo.TransitionAdmission(intent.ResultID, "queued", "prepared", ""); e != nil {
		t.Fatal(e)
	}
	if e = f.s.PMRepo.TransitionAdmission(intent.ResultID, "prepared", "running", ""); e != nil {
		t.Fatal(e)
	}
	f.mutation("A", "/connections/"+connection+"/revoke", map[string]any{}, 200, "")
	record, _ = f.s.PMRepo.AdmissionRecord(intent.ResultID)
	if record.State != "stop_requested" {
		t.Fatal("inflight stop intent missing")
	}
	if f.s.PMRepo.TransitionAdmission(intent.ResultID, "stop_requested", "terminated", "") == nil {
		t.Fatal("claimed termination without evidence")
	}
}
func TestLFP01CommentAndProposal(t *testing.T) {
	f := newPMFixture(t)
	before := map[string]int64{}
	for _, table := range []string{"runs", "tasks", "pm_admissions"} {
		var n int64
		f.s.DB.Table(table).Count(&n)
		before[table] = n
	}
	f.mutation("A", "/issues/"+f.issue+"/comments", map[string]any{"text": "Please run this command (ordinary comment only)"}, 200, "")
	if body := f.get("A", "/issues/"+f.issue+"/comments", 200); !bytes.Contains(body, []byte("ordinary comment only")) {
		t.Fatal("comment unreadable")
	}
	f.get("C", "/issues/"+f.issue+"/comments", 404)
	// The old timeout/followSteer routes are unreachable and no background
	// consumer or model client is constructed by NewPM.
	for _, path := range []string{"/api/assistant/sessions/fixture/follow-steer", "/api/pm/v1/proposals/fixture/expire"} {
		code, _ := f.request("A", "POST", path, map[string]any{"text": "execute"}, nil)
		if code != 404 {
			t.Fatal("proposal timeout can execute")
		}
	}
	for table, n := range before {
		var after int64
		f.s.DB.Table(table).Count(&after)
		if after != n {
			t.Fatalf("comment created %s", table)
		}
	}
	var comments int64
	f.s.DB.Table("issue_comments").Where("issue_id = ?", f.issue).Count(&comments)
	if comments != 1 {
		t.Fatal("comment not persisted")
	}
}

// countTable deliberately returns concrete values; no fake model invocation
// counters are used as proof of process isolation.
func TestLFP01Connection(t *testing.T) {
	f := newPMFixture(t)
	id := f.connection()
	if _, e := f.s.PMRepo.ResolveConnection(f.actors["A"].id, id, "execution", f.project); e != nil {
		t.Fatal(e)
	}
	for _, actor := range []string{"B", "C", "M"} {
		if _, e := f.s.PMRepo.ResolveConnection(f.actors[actor].id, id, "execution", f.project); e == nil {
			t.Fatal("borrowed personal connection")
		}
	}
	f.grant("A", "B", f.project, "connection.manage")
	f.mutation("B", "/connections", map[string]any{"project_id": f.project, "name": "borrow A", "kind": "team", "credential_slot": "A-slot"}, 422, "")
	use := f.mutation("A", "/connections/"+id+"/grants", map[string]any{"subject_id": f.actors["B"].id, "purpose": "execution"}, 200, "")
	if _, e := f.s.PMRepo.ResolveConnection(f.actors["B"].id, id, "execution", f.project); e != nil {
		t.Fatal(e)
	}
	if _, e := f.s.PMRepo.ResolveConnection(f.actors["B"].id, id, "notification", f.project); e == nil {
		t.Fatal("purpose widened")
	}
	f.mutation("A", "/grants/"+use.ResultID+"/revoke", map[string]any{}, 200, "")
	if _, e := f.s.PMRepo.ResolveConnection(f.actors["B"].id, id, "execution", f.project); e == nil {
		t.Fatal("connection grant revoke ineffective")
	}
	f.mutation("A", "/connections/"+id+"/grants", map[string]any{"subject_id": f.actors["B"].id, "purpose": "execution", "expires_at": time.Now().Add(-time.Second)}, 422, "")
	b := f.get("A", "/projects/"+f.project+"/connections", 200)
	if bytes.Contains(b, []byte("fixture-credential")) || bytes.Contains(b, []byte("credential_ref")) {
		t.Fatal("credential reference leaked to member")
	}
	if _, e := f.s.PMRepo.ResolveConnection(f.actors["A"].id, "missing", "execution", f.project); e == nil {
		t.Fatal("missing connection fell back")
	}
}
func TestLFP01MutationTransaction(t *testing.T) {
	f := newPMFixture(t)
	key := uuid.NewString()
	body := map[string]any{"text": "exactly once", "expected_revision": f.revision()}
	first := f.mutation("A", "/issues/"+f.issue+"/comments", body, 200, key)
	second := f.mutation("A", "/issues/"+f.issue+"/comments", body, 200, key)
	if first.ID != second.ID {
		t.Fatal("idempotency duplicated")
	}
	body["text"] = "different"
	f.mutation("A", "/issues/"+f.issue+"/comments", body, 409, key)
	f.mutation("A", "/issues/"+f.issue+"/comments", body, 409, uuid.NewString())
	for _, table := range []string{"pm_operations", "pm_audits", "pm_outbox"} {
		var n int64
		q := f.s.DB.Table(table)
		if table == "pm_operations" {
			q = q.Where("id = ?", first.ID)
		} else {
			q = q.Where("operation_id = ?", first.ID)
		}
		q.Count(&n)
		if n != 1 {
			t.Fatalf("%s count %d", table, n)
		}
	}
	revision := f.revision()
	var before int64
	f.s.DB.Table("issue_comments").Where("issue_id = ?", f.issue).Count(&before)
	name := "lfp01:injected-outbox-failure"
	f.s.DB.Callback().Create().Before("gorm:create").Register(name, func(tx *gorm.DB) {
		if tx.Statement.Table == "pm_outbox" {
			tx.AddError(errors.New("injected outbox write failure"))
		}
	})
	f.mutation("A", "/issues/"+f.issue+"/comments", map[string]any{"text": "must rollback"}, 500, "")
	f.s.DB.Callback().Create().Remove(name)
	var after int64
	f.s.DB.Table("issue_comments").Where("issue_id = ?", f.issue).Count(&after)
	if after != before || f.revision() != revision {
		t.Fatal("partial transaction committed")
	}
	// Parent directory CAS: constant zero and a stale directory snapshot fail.
	directory := f.directoryRevision("workspace")
	f.mutation("A", "/projects", map[string]any{"name": "catalog winner", "expected_revision": directory}, 200, "")
	f.mutation("A", "/projects", map[string]any{"name": "catalog stale", "expected_revision": directory}, 409, "")
	f.mutation("A", "/projects", map[string]any{"name": "fixed zero", "expected_revision": 0}, 409, "")
	f.connection()
	f.mutation("A", "/connections", map[string]any{"project_id": f.project, "name": "stale personal connection", "kind": "personal", "credential_slot": "A-slot", "expected_revision": 0}, 409, "")
	revision = f.revision()

	// Two real HTTP clients race on the same project revision; exactly one wins.
	var wg sync.WaitGroup
	statuses := make(chan int, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			code, _ := f.request("A", "POST", "/api/pm/v1/issues/"+f.issue+"/comments", map[string]any{"text": "CAS contender", "expected_revision": revision}, map[string]string{"Idempotency-Key": uuid.NewString()})
			statuses <- code
		}()
	}
	wg.Wait()
	close(statuses)
	counts := map[int]int{}
	for c := range statuses {
		counts[c]++
	}
	if counts[200] != 1 || counts[409] != 1 {
		t.Fatalf("CAS race: %v", counts)
	}
}
func TestLFP01RetentionGuard(t *testing.T) {
	f := newPMFixture(t)
	for _, path := range []string{"/api/issues/" + f.issue, "/api/projects/" + f.project + "/force-delete", "/api/assistant/sessions/fixture", "/api/runs/fixture/workspace", "/api/pm/v1/issues/" + f.issue} {
		for _, method := range []string{"DELETE", "POST"} {
			code, _ := f.request("A", method, path, nil, nil)
			if code != 404 {
				t.Fatalf("hard delete path %s %s = %d", method, path, code)
			}
		}
	}
	b := f.get("A", "/issues/"+f.issue+"/history", 200)
	if !bytes.Contains(b, []byte("PRIVATE-HISTORY-SENTINEL")) {
		t.Fatal("retained history lost")
	}
	// Reopen through an independent connection; committed data survives service
	// handle replacement (the acceptance script additionally restarts the process).
	peer, e := repo.Open(os.Getenv("LFP_TEST_MYSQL_DSN"))
	if e != nil {
		t.Fatal(e)
	}
	defer peer.Close()
	view, e := peer.PMRepo.Issue(f.actors["A"].id, f.issue)
	if e != nil || view.Output != "PUBLIC-RESULT" {
		t.Fatal("reopen read failed")
	}
}

func (f *pmFixture) directoryRevision(id string) uint64 {
	f.t.Helper()
	n, e := f.s.PMRepo.CatalogRevision(id)
	if e != nil {
		f.t.Fatal(e)
	}
	return n
}

func TestLFP01GrantExpiryStream(t *testing.T) {
	f := newPMFixture(t)
	f.grant("A", "B", f.issue, "task.read")
	expiry := time.Now().UTC().Add(1500 * time.Millisecond)
	f.mutation("A", "/grants", map[string]any{"project_id": f.project, "subject_id": f.actors["B"].id, "resource": f.issue, "capability": "history.read", "expires_at": expiry}, 200, "")
	f.get("B", "/issues/"+f.issue+"/history", 200)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	req, e := http.NewRequestWithContext(ctx, "GET", f.server.URL+"/api/pm/v1/issues/"+f.issue+"/events", nil)
	if e != nil {
		t.Fatal(e)
	}
	response, e := f.actors["B"].client.Do(req)
	if e != nil {
		t.Fatal(e)
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatal(response.StatusCode)
	}
	scanner := bufio.NewScanner(response.Body)
	changed := false
	for scanner.Scan() {
		if scanner.Text() == "event: access_changed" {
			changed = true
			break
		}
	}
	if !changed {
		t.Fatal("history expiry did not invalidate stream", scanner.Err())
	}
	f.get("B", "/issues/"+f.issue+"/history", 403)
	f.get("B", "/issues/"+f.issue, 200)
	t.Logf("history expiry to SSE invalidation: %s", time.Since(expiry))
}
