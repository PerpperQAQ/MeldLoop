# PM identity API v1 (LFP-01)

This schema is the implementation contract for the isolated PM entry point. It uses the existing projects, issues, issue_comments and assistant_sessions tables, plus migration 029. No legacy routes, schedulers, implicit model calls or legacy credentials are installed in this mode. The legacy binary remains a separate, unaudited mode and must not share this database or listener.

Authentication: RS256 JWT with exact configured issuer/audience/kid, exp and nbf. POST /api/pm/v1/session accepts Authorization Bearer and the configured Origin. It issues a Secure, HttpOnly, host-only __Host-lfp_session cookie containing the signed assertion. Mutations require exact Origin and X-CSRF-Token derived from the current assertion and the server session secret. Proxy/actor headers have no identity semantics. GET /api/pm/v1/me supplies current subject and CSRF token. Private responses use no-store. Production requires HTTPS.

All business writes require Idempotency-Key (1–128 ASCII bytes), expected_revision (project CAS; workspace directory revision for project creation; personal connection directory revision for personal connection creation), and JSON with unknown fields rejected. Each success commits a PM operation, audit and outbox event with the business change. Same-key/same-request replay rechecks current capability; changed parameters or stale revisions return 409. Failure rolls everything back. Responses are {request_id,data} or {request_id,error:{code}}. Unreadable objects return 404; visible but forbidden operations 403; absent auth 401; invalid schema 422. No secret is included in errors.

| Method /api/pm/v1 path | Body / access |
| --- | --- |
| POST /projects | name; authenticated creator; expected_revision from GET /projects revision |
| GET /projects | projects with current project.read or an active task.read grant |
| POST /projects/:project/issues | title, output; task.create |
| GET /projects/:project/issues | current task.read object set; count uses same set |
| GET /issues/:issue | task.read; title/status/output only |
| GET /issues/:issue/history | history.read; all existing messages |
| GET /issues/:issue/events | task.read; bound auth revision; live recheck before each event |
| GET /projects/:project/search and /export | same object set as issue list; no private history |
| GET /me/capabilities?issue_id=... | task.read; current capabilities and project/auth revisions |
| GET /issues/:issue/comments | task.read; only PM subject comments |
| POST /issues/:issue/comments | text; comment.write; no execution side effects |
| POST /issues/:issue/history-requests | acknowledge_full_history=true; task.read; pending request |
| POST /history-requests/:request/decisions | decision=approved/rejected; history.manage + history.read; no self approval |
| POST /grants | project_id,subject_id,resource,capability,expires_at; member.manage and delegated capability; history uses explicit history.manage |
| POST /grants/:grant/revoke | member.manage/history.manage/connection owner as applicable |
| GET /projects/:project/grants | member.manage; metadata only |
| GET /projects/:project/history-requests | own requests, or history.manage |
| POST /connections | project_id,name,kind=personal/team,credential_slot; connection.manage; slot registered by trusted config for exact issuer/sub |
| GET /projects/:project/connections | owner or current connection.use grant; metadata only |
| POST /connections/:connection/grants | subject_id,purpose=execution; connection owner; requires existing subject |
| POST /connections/:connection/revoke | connection owner; disables connection and invalidates pending/running admissions |
| POST /connections/:connection/reauthorize | Original owner reauthorizes the same personal connection using its registered credential slot and the expected project revision. Other members need a new execution grant. |
| GET /operations/:operation | original actor only plus current source capability; no cached privileged replay |

Resource is a server-verified issue ID or project ID. history.read/history.manage/task.execute/task.stop/approval.decide are issue-scoped; no wildcard history inheritance. Initial creator capabilities are explicit grant records. A maintainer granted task.create/member.manage can administer metadata but cannot read or self-grant private history. Connection use is purpose-bound to a separate connection resource; actual credential_ref is returned only by the internal ResolveConnection contract, never to task tools.

Revocation increments the project auth revision atomically, cancels queued admissions and marks running admissions stop_requested. The runtime must stop and inspect before marking terminated/isolated; until then it blocks successor writers. Existing cookies remain valid identity proofs but do not cache capabilities. SSE cursors and execution tickets carry auth_revision and fail after changes. LFP-02 supplies real process-stop evidence.

Disabled paths return ENTRYPOINT_DISABLED (404), including old hard deletes, force delete, all old /api routes, /mcp, /worker, /internal, legacy session tools, terminal, browser, schedules, notifications and unaudited preview/attachment paths. No fallback to the legacy router or worker occurs. LFP-02 may add only separately authorized execution endpoints.

Catalog CAS follows LF-V2.0 08A section 3: GET /projects returns {items,revision}, and GET /projects/:project/connections returns {items,personal_directory_revision}. A new personal connection uses that directory revision; a team connection uses its project revision. A constant zero is not accepted after the corresponding directory changes. Initial workspace CAS root is installed by the explicit SQL migration. Subject registration creates that subject's personal connection directory, not a startup seed.

Capability names follow LF-V2.0: task.create, task.execute, task.stop, approval.decide and member.manage. Narrow comment.write, history.manage and connection.manage capabilities name the additional management checks used by this package; they do not confer reading/execution implicitly.

Initial identity registration uses the signed issuer/sub hash as its server-derived idempotency key. Subject, personal catalog, operation, audit and outbox commit in one transaction; later identity reads do not write. Recovery emits only a generic request-correlated error and never dumps request headers/cookies.

SSE cursors also bind the complete live capability snapshot. Natural expiry of history.read triggers access_changed even if task.read and auth_revision remain unchanged; the page clears retained private history and reloads capabilities.
