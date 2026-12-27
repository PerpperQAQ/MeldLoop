package repo

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"agentflow/internal/authorization"
	"agentflow/internal/domain"
	"agentflow/internal/reviewbundle"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// PMRepo owns only the V2 authorization/operation domain. Existing business
// records are written in the same transaction rather than copied into new tables.
type PMRepo struct {
	*deps
	reviews          reviewbundle.Registry
	hostedDeliveries map[string]reviewbundle.HostedDelivery
	devSources       reviewbundle.DevSources
	impactVerifiers  map[string]ed25519.PublicKey
	workspaceBases   map[string]string
}

// SetWorkspaceBases binds server-verified seed commits before any requests are served.
func (r *PMRepo) SetWorkspaceBases(bases map[string]string) { r.workspaceBases = bases }
func (r *PMRepo) withDB(db *gorm.DB) *PMRepo {
	return &PMRepo{deps: &deps{DB: db}, workspaceBases: r.workspaceBases, impactVerifiers: r.impactVerifiers, reviews: r.reviews, hostedDeliveries: r.hostedDeliveries, devSources: r.devSources}
}

type PMError struct {
	Status int
	Code   string
}

func (e *PMError) Error() string            { return e.Code }
func pmError(status int, code string) error { return &PMError{status, code} }

var pmNotFound = &PMError{404, "NOT_FOUND"}
var pmForbidden = &PMError{403, "FORBIDDEN"}

// ExistingSubject never registers a new identity when inspecting a recovery copy.
func (r *PMRepo) ExistingSubject(c authorization.Claims) (domain.PMSubject, error) {
	var stored domain.PMSubject
	err := r.DB.Where("identity_hash = ?", authorization.Key(c.Issuer, c.Subject)).Take(&stored).Error
	if err != nil || stored.Issuer != c.Issuer || stored.Sub != c.Subject {
		return stored, pmForbidden
	}
	return stored, nil
}

func (r *PMRepo) Subject(c authorization.Claims) (domain.PMSubject, error) {
	hash := authorization.Key(c.Issuer, c.Subject)
	var stored domain.PMSubject
	e := r.DB.Where("identity_hash = ?", hash).First(&stored).Error
	if e == nil {
		if stored.Issuer != c.Issuer || stored.Sub != c.Subject {
			return stored, pmForbidden
		}
		return stored, nil
	}
	if !errors.Is(e, gorm.ErrRecordNotFound) {
		return stored, e
	}
	now := time.Now().UTC()
	candidate := domain.PMSubject{ID: uuid.NewString(), IdentityHash: hash, Issuer: c.Issuer, Sub: c.Subject, DisplayName: c.Name, CreatedAt: now}
	e = r.DB.Transaction(func(tx *gorm.DB) error {
		if e := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&candidate).Error; e != nil {
			return e
		}
		if e := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("identity_hash = ?", hash).First(&stored).Error; e != nil {
			return e
		}
		if stored.Issuer != c.Issuer || stored.Sub != c.Subject {
			return pmForbidden
		}
		if stored.ID != candidate.ID {
			return nil
		}
		if e := tx.Create(&domain.PMCatalog{ID: "connections:" + stored.ID}).Error; e != nil {
			return e
		}
		op := domain.PMOperation{ID: uuid.NewString(), SubjectID: stored.ID, Action: "identity.register", Resource: stored.ID, ReadCapability: "identity.self", ScopeHash: authorization.Key("identity.register", hash), IdempotencyKey: hash, RequestHash: hash, ResultID: stored.ID, Revision: 1, State: "committed", CreatedAt: now}
		if e := tx.Create(&op).Error; e != nil {
			return e
		}
		if e := tx.Create(&domain.PMAudit{ID: uuid.NewString(), OperationID: op.ID, SubjectID: stored.ID, Action: op.Action, CreatedAt: now}).Error; e != nil {
			return e
		}
		return tx.Create(&domain.PMOutbox{ID: uuid.NewString(), OperationID: op.ID, Kind: op.Action, CreatedAt: now}).Error
	})
	return stored, e
}

var PMCapabilities = []string{"project.read", "task.create", "member.manage", "task.read", "comment.write", "history.read", "history.manage", "task.execute", "task.stop", "approval.decide", "connection.manage", "rule.decide", "coordination.review"}

func validCap(cap string) bool {
	for _, c := range PMCapabilities {
		if c == cap {
			return true
		}
	}
	return cap == "connection.use:execution"
}
func hasPM(db *gorm.DB, subject, project, resource, capability string) bool {
	var grants []domain.PMGrant
	// A project grant may convey public task access/commenting, but never history,
	// execution or approval. Those require an explicit issue grant.
	resources := []string{resource}
	if capability == "task.read" || capability == "comment.write" {
		resources = append(resources, project)
	}
	e := db.Clauses(clause.Locking{Strength: "SHARE"}).Select("id").Where("project_id = ? AND subject_id = ? AND resource IN ? AND capability = ? AND state = ? AND (expires_at IS NULL OR expires_at > ?)", project, subject, resources, capability, "active", time.Now().UTC()).Find(&grants).Error
	return e == nil && len(grants) > 0
}
func requirePM(db *gorm.DB, subject, project, resource, cap string) error {
	if hasPM(db, subject, project, resource, cap) {
		return nil
	}
	if hasPM(db, subject, project, resource, "task.read") || hasPM(db, subject, project, project, "project.read") {
		return pmForbidden
	}
	return pmNotFound
}
func (r *PMRepo) Authorize(subject, project, issue, resource, action string, revision uint64) (domain.PMProject, error) {
	var p domain.PMProject
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		if e := tx.Clauses(clause.Locking{Strength: "SHARE"}).Where("project_id = ?", project).First(&p).Error; e != nil {
			return pmNotFound
		}
		if issue != "" {
			var x domain.PMTaskProfile
			if tx.Where("issue_id = ? AND project_id = ?", issue, project).First(&x).Error != nil {
				return pmNotFound
			}
			if resource != issue {
				return pmForbidden
			}
		}
		if e := requirePM(tx, subject, project, resource, action); e != nil {
			return e
		}
		if revision != 0 && revision != p.AuthRevision {
			return pmError(409, "AUTH_REVISION_CHANGED")
		}
		return nil
	})
	return p, err
}
func grantPM(tx *gorm.DB, p, subject, resource, cap string, expires *time.Time) (string, error) {
	h := authorization.Key(p, subject, resource, cap)
	var g domain.PMGrant
	err := tx.Where("binding_hash = ?", h).First(&g).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		g = domain.PMGrant{ID: uuid.NewString(), BindingHash: h, ProjectID: p, SubjectID: subject, Resource: resource, Capability: cap}
	} else if err != nil {
		return "", err
	}
	g.State = "active"
	g.ExpiresAt = expires
	g.UpdatedAt = time.Now().UTC()
	return g.ID, tx.Save(&g).Error
}

type PMMutation struct {
	Owners                 map[string]string `json:"owners,omitempty"`
	Checks                 map[string]string `json:"checks,omitempty"`
	Evidence               string            `json:"evidence,omitempty"`
	Signature              string            `json:"signature,omitempty"`
	Acceptance             string            `json:"acceptance,omitempty"`
	SourceRefs             []string          `json:"source_refs,omitempty"`
	CandidateRef           string            `json:"candidate_ref,omitempty"`
	ProjectID              string            `json:"project_id,omitempty"`
	ExpectedRevision       *uint64           `json:"expected_revision"`
	Name                   string            `json:"name,omitempty"`
	Title                  string            `json:"title,omitempty"`
	Output                 string            `json:"output,omitempty"`
	Text                   string            `json:"text,omitempty"`
	SubjectID              string            `json:"subject_id,omitempty"`
	Resource               string            `json:"resource,omitempty"`
	Capability             string            `json:"capability,omitempty"`
	ExpiresAt              *time.Time        `json:"expires_at,omitempty"`
	AcknowledgeFullHistory bool              `json:"acknowledge_full_history,omitempty"`
	Decision               string            `json:"decision,omitempty"`
	Kind                   string            `json:"kind,omitempty"`
	CredentialSlot         string            `json:"credential_slot,omitempty"`
	Purpose                string            `json:"purpose,omitempty"`
	ConnectionID           string            `json:"connection_id,omitempty"`
}
type PMCredentialSlot struct {
	IdentityHash string
	Reference    string
}

// Mutate serializes changes against the project row. Authentication and current
// capability checks precede both idempotency replay and revision comparison.
func (r *PMRepo) Mutate(actor, action, target, key string, req PMMutation, slots map[string]PMCredentialSlot) (domain.PMOperation, error) {
	var op domain.PMOperation
	if req.ExpectedRevision == nil || len(key) < 1 || len(key) > 128 {
		return op, pmError(422, "INVALID_MUTATION")
	}
	for _, c := range key {
		if c < 33 || c > 126 {
			return op, pmError(422, "INVALID_IDEMPOTENCY_KEY")
		}
	}
	body, _ := json.Marshal(req)
	if len(body) > 32768 {
		return op, pmError(422, "PAYLOAD_TOO_LARGE")
	}
	requestHash := authorization.Key(string(body))
	project := req.ProjectID
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		var actorRow domain.PMSubject
		if tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", actor).First(&actorRow).Error != nil {
			return pmNotFound
		}
		var profile domain.PMTaskProfile
		var candidate domain.PMRuleVersion
		var check domain.PMCoordinationCheck
		var decision domain.PMImpactDecision
		var bundle domain.PMFixedReview
		var item domain.PMImpactItem
		var grant domain.PMGrant
		var hr domain.PMHistoryRequest
		var conn domain.PMConnection
		resource := target
		cap := "task.create"
		switch action {
		case "project.create":
			project = ""
			cap = ""
			resource = ""
		case "bundle.register", "bundle.act":
			decisionID := target
			if action == "bundle.act" {
				if tx.Take(&bundle, "id=?", target).Error != nil {
					return pmNotFound
				}
				decisionID = bundle.DecisionID
			}
			var err error
			decision, check, err = r.withDB(tx).reviewScope(decisionID)
			if err != nil {
				return err
			}
			project, resource, cap = decision.ProjectID, decision.ProjectID, "rule.decide"
		case "impact.confirm":
			if tx.Take(&check, "id=?", target).Error != nil {
				return pmNotFound
			}
			project, resource, cap = check.ProjectID, check.ProjectID, "rule.decide"
		case "impact.advance":
			if tx.Take(&item, "id=?", target).Error != nil || tx.Take(&decision, "id=?", item.DecisionID).Error != nil || tx.Take(&check, "id=?", decision.CheckID).Error != nil {
				return pmNotFound
			}
			project, resource, cap = decision.ProjectID, item.IssueID, "task.execute"
			if req.Decision == "approve_waiver" || req.Decision == "reject_waiver" {
				resource, cap = project, "rule.decide"
			} else if actor != item.Owner {
				return pmNotFound
			}
		case "reminder.policy":
			project, resource, cap = target, target, "coordination.review"
		case "rule.propose":
			project, resource, cap = target, target, "rule.decide"
		case "rule.confirm":
			if tx.First(&candidate, "id = ?", target).Error != nil {
				return pmNotFound
			}
			project, resource, cap = candidate.ProjectID, candidate.ProjectID, "rule.decide"
		case "context.prepare", "brief.configure":
			if tx.First(&profile, "issue_id = ?", target).Error != nil {
				return pmNotFound
			}
			project, cap = profile.ProjectID, "task.read"
			if action == "brief.configure" {
				resource, cap = project, "task.create"
			}
		case "task.participation":
			if tx.Take(&profile, "issue_id=?", target).Error != nil {
				return pmNotFound
			}
			project, resource, cap = profile.ProjectID, target, "member.manage"
		case "issue.create":
			project = target
			resource = target
		case "comment.create", "history.request", "execution.prepare":
			if tx.Where("issue_id = ?", target).First(&profile).Error != nil {
				return pmNotFound
			}
			project = profile.ProjectID
			if action == "execution.prepare" {
				cap = "task.execute"
			} else if action == "comment.create" {
				cap = "comment.write"
			} else {
				cap = "task.read"
			}
		case "history.decide":
			if tx.Where("id = ?", target).First(&hr).Error != nil {
				return pmNotFound
			}
			project = hr.ProjectID
			resource = hr.IssueID
			cap = "history.manage"
		case "grant.create":
			resource = req.Resource
			cap = "member.manage"
		case "grant.revoke":
			if tx.Where("id = ?", target).First(&grant).Error != nil {
				return pmNotFound
			}
			project = grant.ProjectID
			resource = grant.Resource
			cap = "member.manage"
		case "connection.create":
			resource = project
			cap = "connection.manage"
		case "connection.grant", "connection.revoke", "connection.reauthorize":
			if tx.Where("id = ?", target).First(&conn).Error != nil {
				return pmNotFound
			}
			project = conn.ProjectID
			resource = project
			cap = "connection.manage"
		default:
			return pmError(404, "ENTRYPOINT_DISABLED")
		}
		var p domain.PMProject
		var catalog domain.PMCatalog
		usesCatalog := action == "project.create" || (action == "connection.create" && req.Kind == "personal")
		if usesCatalog {
			catalog.ID = "workspace"
			if action == "connection.create" {
				catalog.ID = "connections:" + actor
			}
			if e := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&catalog, "id = ?", catalog.ID).Error; e != nil {
				return e
			}
		}
		if action != "project.create" {
			if tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("project_id = ?", project).First(&p).Error != nil {
				return pmNotFound
			}
			authResource := resource
			if cap == "member.manage" {
				authResource = project
			}
			if project != p.ProjectID {
				return pmNotFound
			}
			if e := requirePM(tx, actor, project, authResource, cap); e != nil {
				return e
			}
		}
		if check.ID != "" {
			if !impactReadable(tx, actor, check) {
				return pmNotFound
			}
			if cap == "rule.decide" && !hasPM(tx, actor, project, project, "coordination.review") {
				return pmForbidden
			}
			// Reload mutable workflow state after acquiring the project write lock.
			if item.ID != "" {
				if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Take(&item, "id=?", item.ID).Error; err != nil {
					return err
				}
			}
		}
		if action == "brief.configure" || action == "task.participation" {
			if err := requirePM(tx, actor, project, profile.IssueID, "task.read"); err != nil {
				return err
			}
		}
		if action == "history.decide" && (hr.SubjectID == actor || !hasPM(tx, actor, project, resource, "history.read")) {
			return pmForbidden
		}
		if action == "grant.create" || action == "grant.revoke" {
			wanted := req.Capability
			if action == "grant.revoke" {
				wanted = grant.Capability
			}
			if strings.HasPrefix(wanted, "history.") {
				if !hasPM(tx, actor, project, resource, "history.manage") || !hasPM(tx, actor, project, resource, "history.read") {
					return pmForbidden
				}
			} else if strings.HasPrefix(wanted, "connection.use:") {
				var c domain.PMConnection
				if tx.Where("id = ? AND project_id = ?", resource, project).First(&c).Error != nil || c.OwnerID != actor {
					return pmForbidden
				}
			} else if action == "grant.create" && !hasPM(tx, actor, project, resource, wanted) {
				if (wanted != "rule.decide" && wanted != "coordination.review") || req.SubjectID != actor || req.Resource != project {
					return pmForbidden
				}
				// A project creator can provision a subsequently introduced project role once.
				// An existing revoked grant must always stay revoked.
				var ownerCount, prior int64
				if err := tx.Model(&domain.PMOperation{}).Where("project_id=? AND subject_id=? AND action='project.create'", project, actor).Count(&ownerCount).Error; err != nil {
					return err
				}
				if err := tx.Model(&domain.PMGrant{}).Where("project_id=? AND subject_id=? AND resource=? AND capability=?", project, actor, project, wanted).Count(&prior).Error; err != nil {
					return err
				}
				if ownerCount != 1 || prior != 0 {
					return pmForbidden
				}
			}
		}
		if (action == "connection.grant" || action == "connection.revoke" || action == "connection.reauthorize") && conn.OwnerID != actor {
			return pmForbidden
		}
		if action == "connection.reauthorize" {
			slot, ok := slots[req.CredentialSlot]
			if !ok || conn.Kind != "personal" || slot.IdentityHash != actorRow.IdentityHash || slot.Reference == "" || slot.Reference != conn.CredentialRef {
				return pmError(422, "CONNECTION_UNAVAILABLE")
			}
		}
		scope := authorization.Key(actor, project, action, target)
		e := tx.Where("scope_hash = ? AND idempotency_key = ?", scope, key).First(&op).Error
		if e == nil {
			if action == "project.create" {
				if err := requirePM(tx, actor, op.ProjectID, op.ProjectID, "project.read"); err != nil {
					return err
				}
			}
			if op.RequestHash != requestHash {
				return pmError(409, "IDEMPOTENCY_CONFLICT")
			}
			return nil
		}
		if !errors.Is(e, gorm.ErrRecordNotFound) {
			return e
		}
		expectedParent := p.Revision
		if usesCatalog {
			expectedParent = catalog.Revision
		}
		if *req.ExpectedRevision != expectedParent {
			return pmError(409, "REVISION_CONFLICT")
		}
		now := time.Now().UTC()
		result := ""
		authChange := false
		var access *AccessEvent
		var binding string
		switch action {
		case "project.create":
			if strings.TrimSpace(req.Name) == "" || len(req.Name) > 255 {
				return pmError(422, "INVALID_NAME")
			}
			project = uuid.NewString()
			p = domain.PMProject{ProjectID: project, AuthRevision: 1}
			payload, _ := json.Marshal(domain.Project{ID: project, Name: req.Name, CreatedAt: now, UpdatedAt: now})
			if e := tx.Create(&projectRow{ID: project, Name: req.Name, Payload: payload, Created: &now, Updated: &now}).Error; e != nil {
				return e
			}
			if e := tx.Create(&p).Error; e != nil {
				return e
			}
			for _, c := range []string{"project.read", "task.create", "member.manage", "task.read", "comment.write", "connection.manage", "rule.decide", "coordination.review"} {
				if _, e := grantPM(tx, project, actor, project, c, nil); e != nil {
					return e
				}
			}
			result = project
		case "issue.create":
			if strings.TrimSpace(req.Title) == "" || len(req.Title) > 512 || len(req.Output) > 16000 {
				return pmError(422, "INVALID_ISSUE")
			}
			result = uuid.NewString()
			session := uuid.NewString()
			payload, _ := json.Marshal(domain.Issue{ID: result, ProjectID: project, Title: req.Title, Status: "todo", Source: "local"})
			if e := tx.Create(&issueRow{ID: result, ProjectID: project, Title: req.Title, Status: "todo", Source: "local", Payload: payload, Created: &now, Updated: &now}).Error; e != nil {
				return e
			}
			payload, _ = json.Marshal(domain.AssistantSession{ID: session, IssueID: result, ProjectID: project, Title: req.Title})
			if e := tx.Create(&assistantSessionRow{ID: session, ProjectID: project, Title: req.Title, Payload: payload, Created: &now, Updated: &now}).Error; e != nil {
				return e
			}
			if e := tx.Create(&domain.PMTaskProfile{IssueID: result, ProjectID: project, SessionID: session, Output: req.Output}).Error; e != nil {
				return e
			}
			for _, c := range []string{"task.read", "comment.write", "history.read", "history.manage", "task.execute", "task.stop", "approval.decide"} {
				if _, e := grantPM(tx, project, actor, result, c, nil); e != nil {
					return e
				}
			}
			authChange = true
		case "bundle.register":
			result, e = r.withDB(tx).registerReview(actor, decision, check, req.CandidateRef, p.Revision+1)
			if e != nil {
				return e
			}
		case "bundle.act":
			result, e = r.withDB(tx).reviewAction(actor, bundle, decision, check, req, p.Revision+1)
			if e != nil {
				return e
			}

		case "impact.confirm", "impact.advance":
			current, err := impactCurrent(tx, check)
			if err != nil {
				return err
			}
			if !current {
				return pmError(409, "IMPACT_SOURCES_STALE")
			}
			if action == "impact.confirm" {
				result, e = r.withDB(tx).confirmImpact(actor, check, p.Revision+1, req)
			} else {
				result = item.ID
				e = r.withDB(tx).advanceImpact(actor, decision, item, req)
			}
			if e != nil {
				return e
			}
		case "reminder.policy":
			if err := setReminderPolicy(tx, actor, project, req); err != nil {
				return err
			}
			result = project
		case "rule.propose":
			result, e = proposeRule(tx, actor, project, req)
			if e != nil {
				return e
			}
		case "rule.confirm":
			result, e = confirmRule(tx, actor, candidate, req.CandidateRef)
			if e != nil {
				return e
			}
		case "brief.configure":
			result, e = writeBrief(tx, actor, profile, req)
			if e != nil {
				return e
			}
		case "context.prepare":
			result, e = r.withDB(tx).saveContext(actor, target, req.SourceRefs)
			if e != nil {
				return e
			}
		case "execution.prepare":
			if _, e := (&PMRepo{deps: &deps{DB: tx}}).ResolveConnection(actor, req.ConnectionID, "execution", project); e != nil {
				return e
			}
			var active int64
			if e := tx.Model(&domain.PMAdmission{}).Where("issue_id = ? AND state NOT IN ?", target, []string{"cancelled", "terminated", "isolated"}).Count(&active).Error; e != nil {
				return e
			}
			if active > 0 {
				return pmError(409, "WRITER_UNRESOLVED")
			}
			var previous domain.PMAdmission
			e := tx.Where("issue_id = ?", target).Order("generation DESC").First(&previous).Error
			if e != nil && !errors.Is(e, gorm.ErrRecordNotFound) {
				return e
			}
			admission := domain.PMAdmission{ID: uuid.NewString(), ProjectID: project, IssueID: target, SubjectID: actor, ConnectionID: req.ConnectionID, AuthRevision: p.AuthRevision, Generation: previous.Generation + 1, State: "queued", UpdatedAt: now}
			result = admission.ID
			if e := tx.Create(&admission).Error; e != nil {
				return e
			}
		case "comment.create":
			if strings.TrimSpace(req.Text) == "" || len(req.Text) > 12000 {
				return pmError(422, "INVALID_COMMENT")
			}
			result = uuid.NewString()
			payload, _ := json.Marshal(domain.IssueComment{ID: result, IssueID: target, AuthorType: "pm_subject", AuthorID: actor, Body: req.Text, CreatedAt: now})
			if e := tx.Create(&issueCommentRow{ID: result, IssueID: target, Payload: payload, Created: &now}).Error; e != nil {
				return e
			}
		case "history.request":
			if !req.AcknowledgeFullHistory {
				return pmError(422, "FULL_HISTORY_ACK_REQUIRED")
			}
			h := authorization.Key(target, actor)
			var old domain.PMHistoryRequest
			e := tx.Where("binding_hash = ?", h).First(&old).Error
			if e == nil && old.State == "pending" {
				result = old.ID
				break
			}
			if e != nil && !errors.Is(e, gorm.ErrRecordNotFound) {
				return e
			}
			if old.ID == "" {
				old = domain.PMHistoryRequest{ID: uuid.NewString(), ProjectID: project, IssueID: target, SubjectID: actor, BindingHash: h, CreatedAt: now}
			}
			old.State = "pending"
			result = old.ID
			if e := tx.Save(&old).Error; e != nil {
				return e
			}
		case "history.decide":
			if hr.State != "pending" {
				return pmError(409, "REQUEST_ALREADY_DECIDED")
			}
			if req.Decision != "approved" && req.Decision != "rejected" {
				return pmError(422, "INVALID_DECISION")
			}
			access = memberAccessChange(domain.PMGrant{State: hr.State}, project, hr.SubjectID, hr.IssueID, "history.decision", req.Decision, now)
			hr.State = req.Decision
			if e := tx.Save(&hr).Error; e != nil {
				return e
			}
			result = hr.ID
			if req.Decision == "approved" {
				binding, e = grantPM(tx, project, hr.SubjectID, hr.IssueID, "history.read", nil)
				if e != nil {
					return e
				}
				authChange = true
			}
		case "task.participation":
			access, e = changeParticipation(tx, project, target, req.SubjectID, req.Decision, now)
			if e != nil {
				return e
			}
			result = target
		case "grant.create":
			if req.Capability == "task.read" || req.Capability == "project.read" {
				if err := r.withDB(tx).withdrawHidden(project, req.SubjectID); err != nil {
					return err
				}
			}
			if !validCap(req.Capability) || strings.HasPrefix(req.Capability, "connection.use:") {
				return pmError(422, "INVALID_CAPABILITY")
			}
			if req.SubjectID == "" || tx.First(&domain.PMSubject{}, "id = ?", req.SubjectID).Error != nil {
				return pmError(422, "INVALID_SUBJECT")
			}
			if req.ExpiresAt != nil && !req.ExpiresAt.After(now) {
				return pmError(422, "EXPIRED_GRANT")
			}
			if resource != project {
				var x domain.PMTaskProfile
				if tx.Where("issue_id = ? AND project_id = ?", resource, project).First(&x).Error != nil || x.IssueID != resource {
					return pmNotFound
				}
			}
			issueCap := strings.HasPrefix(req.Capability, "history.") || req.Capability == "task.execute" || req.Capability == "task.stop" || req.Capability == "approval.decide"
			projectCap := strings.HasPrefix(req.Capability, "project.") || req.Capability == "member.manage" || req.Capability == "task.create" || req.Capability == "connection.manage" || req.Capability == "rule.decide" || req.Capability == "coordination.review"
			if (issueCap && resource == project) || (projectCap && resource != project) {
				return pmError(422, "INVALID_SCOPE")
			}
			var e error
			var previous domain.PMGrant
			if e = tx.Where("binding_hash=?", authorization.Key(project, req.SubjectID, resource, req.Capability)).Limit(1).Find(&previous).Error; e != nil {
				return e
			}
			access = memberAccessChange(previous, project, req.SubjectID, resource, req.Capability, "active", now)
			result, e = grantPM(tx, project, req.SubjectID, resource, req.Capability, req.ExpiresAt)
			if e != nil {
				return e
			}
			authChange = true
		case "grant.revoke":
			if err := tx.Take(&grant, "id=?", grant.ID).Error; err != nil {
				return err
			}
			access = memberAccessChange(grant, project, grant.SubjectID, grant.Resource, grant.Capability, "revoked", now)
			grant.State = "revoked"
			grant.UpdatedAt = now
			result = grant.ID
			if e := tx.Save(&grant).Error; e != nil {
				return e
			}
			if grant.Capability == "task.read" || grant.Capability == "project.read" {
				if err := r.withDB(tx).withdrawHidden(project, grant.SubjectID); err != nil {
					return err
				}
			}
			authChange = true
		case "connection.create":
			slot, ok := slots[req.CredentialSlot]
			if !ok || slot.IdentityHash != actorRow.IdentityHash || slot.Reference == "" {
				return pmError(422, "CONNECTION_UNAVAILABLE")
			}
			if (req.Kind == "coordination") != (slot.Reference == PMAnalysisCredential) {
				return pmError(422, "INVALID_CONNECTION")
			}
			if len(req.Name) < 1 || len(req.Name) > 128 || (req.Kind != "personal" && req.Kind != "team" && req.Kind != "coordination") {
				return pmError(422, "INVALID_CONNECTION")
			}
			c := domain.PMConnection{ID: uuid.NewString(), ProjectID: project, OwnerID: actor, Name: req.Name, Kind: req.Kind, CredentialRef: slot.Reference, State: "active"}
			if e := tx.Create(&c).Error; e != nil {
				return e
			}
			result = c.ID
			purpose := "connection.use:execution"
			if c.Kind == "coordination" {
				purpose = "connection.use:coordination"
			}
			if _, e := grantPM(tx, project, actor, c.ID, purpose, nil); e != nil {
				return e
			}
			authChange = true
		case "connection.grant":
			if conn.State != "active" || conn.Kind == "coordination" || req.Purpose != "execution" || tx.First(&domain.PMSubject{}, "id = ?", req.SubjectID).Error != nil {
				return pmError(422, "CONNECTION_UNAVAILABLE")
			}
			if req.ExpiresAt != nil && !req.ExpiresAt.After(now) {
				return pmError(422, "EXPIRED_GRANT")
			}
			var e error
			result, e = grantPM(tx, project, req.SubjectID, conn.ID, "connection.use:execution", req.ExpiresAt)
			if e != nil {
				return e
			}
			authChange = true
		case "connection.reauthorize":
			if conn.State != "revoked" {
				return pmError(409, "CONNECTION_NOT_REVOKED")
			}
			// Connection revocation also blocks grants that remain individually active.
			// Only the owner is renewing consent in this transaction.
			if e := tx.Model(&domain.PMGrant{}).Where("project_id = ? AND resource = ? AND state = ? AND subject_id <> ?", project, conn.ID, "active", actor).Updates(map[string]any{"state": "revoked", "updated_at": now}).Error; e != nil {
				return e
			}
			if _, e := grantPM(tx, project, actor, conn.ID, "connection.use:execution", nil); e != nil {
				return e
			}
			if e := tx.Model(&conn).Update("state", "active").Error; e != nil {
				return e
			}
			result = conn.ID
			authChange = true
		case "connection.revoke":
			conn.State = "revoked"
			result = conn.ID
			if e := tx.Save(&conn).Error; e != nil {
				return e
			}
			authChange = true
		}
		if usesCatalog {
			catalog.Revision++
			if e := tx.Save(&catalog).Error; e != nil {
				return e
			}
		}
		p.Revision++
		if authChange {
			p.AuthRevision++
		}
		if e := tx.Save(&p).Error; e != nil {
			return e
		}
		if authChange {
			// Conservatively invalidate every pending ticket in the changed scope.
			if e := tx.Model(&domain.PMAdmission{}).Where("project_id = ? AND state = ?", project, "queued").Updates(map[string]any{"state": "cancelled", "updated_at": now}).Error; e != nil {
				return e
			}
			if e := tx.Model(&domain.PMAdmission{}).Where("project_id = ? AND state IN ?", project, []string{"running", "prepared"}).Updates(map[string]any{"state": "stop_requested", "updated_at": now}).Error; e != nil {
				return e
			}
		}
		readCap := cap
		if cap == "" {
			readCap = "project.read"
			resource = project
		}
		if cap == "member.manage" {
			resource = project
		}
		op = domain.PMOperation{ID: uuid.NewString(), ProjectID: project, SubjectID: actor, Action: action, Resource: resource, ReadCapability: readCap, ScopeHash: scope, IdempotencyKey: key, RequestHash: requestHash, ResultID: result, Revision: p.Revision, State: "committed", CreatedAt: now}
		if e := tx.Create(&op).Error; e != nil {
			return e
		}
		if e := tx.Create(&domain.PMAudit{ID: uuid.NewString(), OperationID: op.ID, ProjectID: project, SubjectID: actor, Action: action, CreatedAt: now}).Error; e != nil {
			return e
		}
		event := domain.PMOutbox{ID: uuid.NewString(), OperationID: op.ID, ProjectID: project, Kind: action, AuthRevision: p.AuthRevision, CreatedAt: now}
		if err := tx.Create(&event).Error; err != nil {
			return err
		}
		if access != nil {
			access.ID = event.ID
			access.Operation = op.ID
			if action == "grant.create" || action == "grant.revoke" {
				binding = result
			}
			if binding != "" {
				var expiry *time.Time
				if action == "grant.create" {
					expiry = req.ExpiresAt
				}
				if err := tx.Create(&PMGrantTerm{EventID: event.ID, BindingID: binding, ExpiresAt: expiry}).Error; err != nil {
					return err
				}
			}
			access.Actor = actor
			access.Revision = p.AuthRevision
			if err := tx.Create(access).Error; err != nil {
				return err
			}
		}
		switch action {
		case "rule.confirm":
			if err := queueBaselineReminders(tx, event, candidate); err != nil {
				return err
			}
			if candidate.ScopeID != project {
				return recordPMChecks(tx, event, p.Revision, candidate.ScopeID, candidate.ID)
			}
		case "brief.configure":
			return recordPMChecks(tx, event, p.Revision, profile.IssueID, "")
		}
		return nil
	})
	return op, err
}

type PMIssueView struct {
	ID        string `json:"id"`
	ProjectID string `json:"project_id"`
	Title     string `json:"title"`
	Status    string `json:"status"`
	Output    string `json:"output"`
}

func (r *PMRepo) IssueScope(issue string) (domain.PMTaskProfile, error) {
	var p domain.PMTaskProfile
	e := r.DB.First(&p, "issue_id = ?", issue).Error
	if e != nil {
		return p, pmNotFound
	}
	return p, nil
}
func (r *PMRepo) Issue(actor, id string) (PMIssueView, error) {
	var v PMIssueView
	p, e := r.IssueScope(id)
	if e != nil {
		return v, e
	}
	_, e = r.Authorize(actor, p.ProjectID, id, id, "task.read", 0)
	if e != nil {
		return v, e
	}
	var row issueRow
	if e = r.DB.First(&row, "id = ?", id).Error; e != nil {
		return v, pmNotFound
	}
	return PMIssueView{id, p.ProjectID, row.Title, row.Status, p.Output}, nil
}
func (r *PMRepo) Projects(actor string) ([]map[string]any, error) {
	result := []map[string]any{}
	var projects []domain.PMProject
	if e := r.DB.Find(&projects).Error; e != nil {
		return nil, e
	}
	for _, p := range projects {
		if e := r.DB.Clauses(clause.Locking{Strength: "SHARE"}).First(&p, "project_id = ?", p.ProjectID).Error; e != nil {
			return nil, e
		}
		visible := hasPM(r.DB, actor, p.ProjectID, p.ProjectID, "project.read")
		if !visible {
			var n int64
			r.DB.Model(&domain.PMGrant{}).Where("project_id = ? AND subject_id = ? AND capability = ? AND state = ? AND (expires_at IS NULL OR expires_at > ?)", p.ProjectID, actor, "task.read", "active", time.Now().UTC()).Count(&n)
			visible = n > 0
		}
		if visible {
			var row projectRow
			if r.DB.First(&row, "id = ?", p.ProjectID).Error == nil {
				result = append(result, map[string]any{"id": p.ProjectID, "name": row.Name, "revision": p.Revision, "auth_revision": p.AuthRevision, "can_create": hasPM(r.DB, actor, p.ProjectID, p.ProjectID, "task.create")})
			}
		}
	}
	return result, nil
}
func (r *PMRepo) Issues(actor, project string) ([]PMIssueView, error) {
	result := []PMIssueView{}
	var profiles []domain.PMTaskProfile
	if e := r.DB.Where("project_id = ?", project).Find(&profiles).Error; e != nil {
		return nil, e
	}
	for _, p := range profiles {
		v, e := r.Issue(actor, p.IssueID)
		if e == nil {
			result = append(result, v)
		}
	}
	if len(result) == 0 && !hasPM(r.DB, actor, project, project, "project.read") {
		return nil, pmNotFound
	}
	return result, nil
}
func (r *PMRepo) History(actor, issue string) ([]map[string]string, error) {
	p, e := r.IssueScope(issue)
	if e != nil {
		return nil, e
	}
	if _, e = r.Authorize(actor, p.ProjectID, issue, issue, "history.read", 0); e != nil {
		return nil, e
	}
	var row assistantSessionRow
	if r.DB.First(&row, "id = ?", p.SessionID).Error != nil {
		return nil, pmNotFound
	}
	var s domain.AssistantSession
	if e = json.Unmarshal(row.Payload, &s); e != nil {
		return nil, e
	}
	result := []map[string]string{}
	for _, m := range s.Messages {
		result = append(result, map[string]string{"role": m.Role, "content": m.Content})
	}
	return result, nil
}
func (r *PMRepo) Capabilities(actor, issue string) (map[string]any, error) {
	p, e := r.IssueScope(issue)
	if e != nil {
		return nil, e
	}
	project, e := r.Authorize(actor, p.ProjectID, issue, issue, "task.read", 0)
	if e != nil {
		return nil, e
	}
	caps := []string{}
	for _, c := range PMCapabilities {
		res := issue
		if strings.HasPrefix(c, "project.") || c == "member.manage" || c == "task.create" || c == "connection.manage" || c == "rule.decide" || c == "coordination.review" {
			res = p.ProjectID
		}
		if hasPM(r.DB, actor, p.ProjectID, res, c) {
			caps = append(caps, c)
		}
	}
	return map[string]any{"project_id": p.ProjectID, "issue_id": issue, "revision": project.Revision, "auth_revision": project.AuthRevision, "capabilities": caps}, nil
}
func (r *PMRepo) Operation(actor, id string) (domain.PMOperation, error) {
	var op domain.PMOperation
	if r.DB.First(&op, "id = ? AND subject_id = ?", id, actor).Error != nil {
		return op, pmNotFound
	}
	if op.Action == "impact.confirm" || op.Action == "impact.advance" || strings.HasPrefix(op.Action, "bundle.") {
		_, err := r.ReadSnapshot(func(s *PMRepo) (any, error) {
			decisionID := op.ResultID
			if strings.HasPrefix(op.Action, "bundle.") {
				bid := op.ResultID
				if op.Action == "bundle.act" {
					var a domain.PMReviewAction
					if s.DB.Take(&a, "id=?", bid).Error != nil {
						return nil, pmNotFound
					}
					bid = a.BundleID
				}
				var b domain.PMFixedReview
				if s.DB.Take(&b, "id=?", bid).Error != nil {
					return nil, pmNotFound
				}
				decisionID = b.DecisionID
			}
			if op.Action == "impact.advance" {
				var item domain.PMImpactItem
				if err := s.DB.Take(&item, "id=?", op.ResultID).Error; err != nil {
					return nil, pmNotFound
				}
				decisionID = item.DecisionID
			}
			var d domain.PMImpactDecision
			var c domain.PMCoordinationCheck
			if s.DB.Take(&d, "id=?", decisionID).Error != nil || s.DB.Take(&c, "id=?", d.CheckID).Error != nil || !impactReadable(s.DB, actor, c) {
				return nil, pmNotFound
			}
			_, e := s.Authorize(actor, op.ProjectID, "", op.Resource, op.ReadCapability, 0)
			return nil, e
		})
		if err != nil {
			return domain.PMOperation{}, err
		}
		return op, nil
	}
	_, e := r.Authorize(actor, op.ProjectID, "", op.Resource, op.ReadCapability, 0)
	return op, e
}
func (r *PMRepo) Grants(actor, project string) ([]domain.PMGrant, error) {
	if _, e := r.Authorize(actor, project, "", project, "member.manage", 0); e != nil {
		return nil, e
	}
	g := []domain.PMGrant{}
	e := r.DB.Where("project_id = ?", project).Find(&g).Error
	return g, e
}
func (r *PMRepo) HistoryRequests(actor, project string) ([]domain.PMHistoryRequest, error) {
	var lock domain.PMProject
	if r.DB.Clauses(clause.Locking{Strength: "SHARE"}).First(&lock, "project_id = ?", project).Error != nil {
		return nil, pmNotFound
	}
	rows := []domain.PMHistoryRequest{}
	if e := r.DB.Where("project_id = ?", project).Find(&rows).Error; e != nil {
		return nil, e
	}
	out := []domain.PMHistoryRequest{}
	for _, x := range rows {
		if x.SubjectID == actor || hasPM(r.DB, actor, project, x.IssueID, "history.manage") {
			out = append(out, x)
		}
	}
	return out, nil
}
func (r *PMRepo) Connections(actor, project string) ([]domain.PMConnection, error) {
	var lock domain.PMProject
	if r.DB.Clauses(clause.Locking{Strength: "SHARE"}).First(&lock, "project_id = ?", project).Error != nil {
		return nil, pmNotFound
	}
	rows := []domain.PMConnection{}
	if e := r.DB.Where("project_id = ? AND state = ?", project, "active").Find(&rows).Error; e != nil {
		return nil, e
	}
	out := []domain.PMConnection{}
	for _, x := range rows {
		if x.OwnerID == actor || hasPM(r.DB, actor, project, x.ID, "connection.use:execution") {
			out = append(out, x)
		}
	}
	return out, nil
}
func (r *PMRepo) ResolveConnection(actor, connection, purpose, project string) (domain.PMConnection, error) {
	var c domain.PMConnection
	if purpose != "execution" || r.DB.First(&c, "id = ? AND project_id = ? AND state = ?", connection, project, "active").Error != nil || !hasPM(r.DB, actor, project, connection, "connection.use:"+purpose) {
		return domain.PMConnection{}, pmError(422, "CONNECTION_UNAVAILABLE")
	}
	return c, nil
}

// PMModels is used only by tests' explicit schema setup. Production runs the
// reviewed SQL migration; opening a PMRepo never writes data or schema.
func PMModels() []any {
	return []any{&PMGrantTerm{}, &PMParticipation{}, &AccessEvent{}, &domain.PMFixedReview{}, &domain.PMReviewAction{}, &domain.PMImpactDecision{}, &domain.PMImpactItem{}, &domain.PMReminderPolicy{}, &domain.PMMemberReminder{}, &domain.PMCoordinationCheck{}, &domain.PMRuleVersion{}, &domain.PMTaskBrief{}, &domain.PMTaskContext{}, &domain.PMCatalog{}, &domain.PMSubject{}, &domain.PMProject{}, &domain.PMTaskProfile{}, &domain.PMGrant{}, &domain.PMHistoryRequest{}, &domain.PMConnection{}, &domain.PMOperation{}, &domain.PMAudit{}, &domain.PMOutbox{}, &domain.PMAdmission{}}
}
func (r *PMRepo) CheckSchema() error {
	for _, m := range PMModels() {
		if !r.DB.Migrator().HasTable(m) {
			return fmt.Errorf("PM schema missing: apply PM migrations 029 through 034 before startup")
		}
	}
	return nil
}

func (r *PMRepo) CatalogRevision(id string) (uint64, error) {
	var c domain.PMCatalog
	e := r.DB.Clauses(clause.Locking{Strength: "SHARE"}).First(&c, "id = ?", id).Error
	return c.Revision, e
}
func (r *PMRepo) ProjectDirectory(actor string) (map[string]any, error) {
	revision, e := r.CatalogRevision("workspace")
	if e != nil {
		return nil, e
	}
	items, e := r.Projects(actor)
	return map[string]any{"items": items, "revision": revision}, e
}
func (r *PMRepo) ConnectionDirectory(actor, project string) (map[string]any, error) {
	revision, e := r.CatalogRevision("connections:" + actor)
	if e != nil {
		return nil, e
	}
	items, e := r.Connections(actor, project)
	return map[string]any{"items": items, "personal_directory_revision": revision}, e
}

// Comments exposes only comments authored through this PM entry point. Native
// conversation/tool messages remain behind the separate full-history grant.
func (r *PMRepo) Comments(actor, issue string) ([]domain.IssueComment, error) {
	p, e := r.IssueScope(issue)
	if e != nil {
		return nil, e
	}
	if _, e = r.Authorize(actor, p.ProjectID, issue, issue, "task.read", 0); e != nil {
		return nil, e
	}
	var rows []issueCommentRow
	if e = r.DB.Where("issue_id = ?", issue).Order("created_at ASC").Find(&rows).Error; e != nil {
		return nil, e
	}
	result := []domain.IssueComment{}
	for _, row := range rows {
		var c domain.IssueComment
		if e = json.Unmarshal(row.Payload, &c); e != nil {
			return nil, e
		}
		if c.AuthorType == "pm_subject" {
			result = append(result, c)
		}
	}
	return result, nil
}

func memberAccessChange(previous domain.PMGrant, project, member, resource, capability, next string, now time.Time) *AccessEvent {
	prior := previous.State
	if prior == "active" && previous.ExpiresAt != nil && !previous.ExpiresAt.After(now) {
		prior = "expired"
	}
	tasks := []string{}
	if resource != project {
		tasks = append(tasks, resource)
	}
	taskIDs, _ := json.Marshal(tasks)
	return &AccessEvent{Source: "member", ProjectID: project, Member: member, Capability: capability, Prior: prior, Subsequent: next, Tasks: taskIDs, At: now}
}
