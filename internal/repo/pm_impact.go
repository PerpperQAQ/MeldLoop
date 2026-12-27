package repo

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"agentflow/internal/domain"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// The project operator pins its trusted validation service's public key.
// The workbench never executes a submitted command or trusts a pasted "pass".
func (r *PMRepo) SetImpactVerifiers(keys map[string]string) error {
	verifiers := map[string]ed25519.PublicKey{}
	for project, value := range keys {
		raw, err := base64.StdEncoding.DecodeString(value)
		if err != nil || len(raw) != ed25519.PublicKeySize || project == "" {
			return errors.New("invalid impact verifier")
		}
		verifiers[project] = ed25519.PublicKey(raw)
	}
	r.impactVerifiers = verifiers
	return nil
}

type PMImpactProof struct {
	Decision string `json:"decision"`
	Revision uint64 `json:"revision"`
	Issue    string `json:"issue"`
	Owner    string `json:"owner"`
	Target   string `json:"target"`
	Stage    string `json:"stage"`
	Base     string `json:"base"`
	Commit   string `json:"commit"`
	Check    string `json:"check"`
	Status   string `json:"status"`
	Artifact string `json:"artifact_sha256"`
}

func hexDigest(s string, n int) bool { _, e := hex.DecodeString(s); return len(s) == n && e == nil }
func (s *PMRepo) verifyImpact(d domain.PMImpactDecision, i domain.PMImpactItem, req PMMutation) (PMImpactProof, error) {
	var p PMImpactProof
	key := s.impactVerifiers[d.ProjectID]
	if len(key) != ed25519.PublicKeySize {
		return p, pmError(409, "IMPACT_VERIFIER_UNCONFIGURED")
	}
	sig, e := base64.StdEncoding.DecodeString(req.Signature)
	if e != nil || !ed25519.Verify(key, []byte(req.Evidence), sig) || json.Unmarshal([]byte(req.Evidence), &p) != nil {
		return p, pmError(422, "INVALID_IMPACT_EVIDENCE")
	}
	if p.Decision != d.ID || p.Revision != d.Revision || p.Issue != i.IssueID || p.Owner != i.Owner || p.Target != d.TargetRef || p.Stage != req.Decision || !hexDigest(p.Base, 40) || !hexDigest(p.Commit, 40) || p.Base == p.Commit || !hexDigest(p.Artifact, 64) || p.Check != i.RequiredCheck || p.Status != "passed" {
		return p, pmError(422, "IMPACT_EVIDENCE_MISMATCH")
	}
	return p, nil
}
func impactReadable(tx *gorm.DB, actor string, c domain.PMCoordinationCheck) bool {
	return hasPM(tx, actor, c.ProjectID, c.LeftIssue, "task.read") && hasPM(tx, actor, c.ProjectID, c.RightIssue, "task.read")
}
func impactCurrent(tx *gorm.DB, c domain.PMCoordinationCheck) (bool, error) {
	var refs []domain.PMRuleVersion
	err := tx.Clauses(clause.Locking{Strength: "SHARE"}).Select("id").Where("project_id=? AND id IN ? AND state='effective'", c.ProjectID, []string{c.LeftRef, c.RightRef}).Find(&refs).Error
	if err != nil || len(refs) != 2 {
		return false, err
	}
	var briefs []domain.PMTaskBrief
	err = tx.Clauses(clause.Locking{Strength: "SHARE"}).Where("(issue_id=? AND JSON_CONTAINS(source_refs,JSON_QUOTE(?))) OR (issue_id=? AND JSON_CONTAINS(source_refs,JSON_QUOTE(?)))", c.LeftIssue, c.RightIssue, c.RightIssue, c.LeftIssue).Find(&briefs).Error
	return len(briefs) > 0, err
}
func (s *PMRepo) confirmImpact(actor string, c domain.PMCoordinationCheck, rev uint64, req PMMutation) (string, error) {
	var f PMComparedSources
	if json.Unmarshal([]byte(c.Comparison), &f) != nil {
		return "", pmError(409, "INVALID_CHECK")
	}
	var model struct{ Result string }
	if c.ModelState == "completed" {
		_ = json.Unmarshal([]byte(c.ModelOutput), &model)
	}
	if f.Result != "candidate" && model.Result != "candidate" {
		return "", pmError(409, "NO_CONFLICT_CANDIDATE")
	}
	if req.CandidateRef != c.LeftRef && req.CandidateRef != c.RightRef {
		return "", pmError(422, "TARGET_SOURCE_REQUIRED")
	}
	if strings.TrimSpace(req.Text) == "" || len(req.Text) > 4000 || len(req.Owners) != 2 || len(req.Checks) != 2 {
		return "", pmError(422, "INCOMPLETE_IMPACT_PLAN")
	}
	var existing int64
	if err := s.DB.Model(&domain.PMImpactDecision{}).Where("check_id=?", c.ID).Count(&existing).Error; err != nil {
		return "", err
	}
	if existing != 0 {
		return "", pmError(409, "DECISION_ALREADY_CONFIRMED")
	}
	d := domain.PMImpactDecision{ID: uuid.NewString(), ProjectID: c.ProjectID, CheckID: c.ID, Revision: rev, TargetRef: req.CandidateRef, HumanActor: actor, Instruction: strings.TrimSpace(req.Text), CreatedAt: time.Now().UTC()}
	rows := []domain.PMImpactItem{}
	for _, issue := range []string{c.LeftIssue, c.RightIssue} {
		owner, check := req.Owners[issue], strings.TrimSpace(req.Checks[issue])
		if check == "" || len(check) > 128 || !hasPM(s.DB, owner, c.ProjectID, issue, "task.execute") || !impactReadable(s.DB, owner, c) {
			return "", pmError(422, "INVALID_IMPACT_ASSIGNMENT")
		}
		rows = append(rows, domain.PMImpactItem{ID: uuid.NewString(), DecisionID: d.ID, IssueID: issue, Owner: owner, RequiredCheck: check, State: "pending"})
	}
	if err := s.DB.Create(&d).Error; err != nil {
		return "", err
	}
	return d.ID, s.DB.Create(&rows).Error
}
func (s *PMRepo) advanceImpact(actor string, d domain.PMImpactDecision, it domain.PMImpactItem, req PMMutation) error {
	bad := pmError(409, "INVALID_IMPACT_TRANSITION")
	switch req.Decision {
	case "acknowledge":
		if it.State != "pending" {
			return bad
		}
		it.State = "acknowledged"
	case "change", "validate":
		if (req.Decision == "change" && it.State != "acknowledged" && it.State != "changed") || (req.Decision == "validate" && it.State != "changed") {
			return bad
		}
		proof, err := s.verifyImpact(d, it, req)
		if err != nil {
			return err
		}
		receipt, _ := json.Marshal(map[string]string{"evidence": req.Evidence, "signature": req.Signature})
		if req.Decision == "change" {
			it.State = "changed"
			it.ChangeRef = proof.Commit
			it.ChangeReceipt = string(receipt)
		} else {
			var signed struct{ Evidence string }
			var change PMImpactProof
			if json.Unmarshal([]byte(it.ChangeReceipt), &signed) != nil || json.Unmarshal([]byte(signed.Evidence), &change) != nil || proof.Base != change.Base || proof.Commit != it.ChangeRef {
				return pmError(409, "CHANGE_REF_MISMATCH")
			}
			it.State = "validated"
			it.ValidationReceipt = string(receipt)
		}
	case "request_waiver":
		if it.State != "acknowledged" || strings.TrimSpace(req.Text) == "" || len(req.Text) > 2000 {
			return bad
		}
		it.State = "waiver_requested"
		it.WaiverReason = req.Text
		it.WaiverReview = ""
		it.Reviewer = ""
	case "approve_waiver", "reject_waiver":
		if it.State != "waiver_requested" || actor == it.Owner || strings.TrimSpace(req.Text) == "" || len(req.Text) > 2000 {
			return bad
		}
		it.State = "acknowledged"
		if req.Decision == "approve_waiver" {
			it.State = "exempted"
		}
		it.Reviewer = actor
		it.WaiverReview = req.Text
	default:
		return pmError(422, "UNKNOWN_IMPACT_ACTION")
	}
	return s.DB.Save(&it).Error
}

type PMDecisionView struct {
	Decision domain.PMImpactDecision `json:"decision"`
	Items    []domain.PMImpactItem   `json:"items"`
	State    string                  `json:"state"`
}

func (r *PMRepo) ImpactPlans(actor, project, issue string) (any, error) {
	return r.ReadSnapshot(func(s *PMRepo) (any, error) {
		return s.impactPlans(actor, project, issue)
	})
}

func (s *PMRepo) impactPlans(actor, project, issue string) ([]PMDecisionView, error) {
	q := s.DB.Table("pm_impact_decisions d").Select("d.*")
	if issue != "" {
		task, err := s.Issue(actor, issue)
		if err != nil {
			return nil, err
		}
		project = task.ProjectID
		q = q.Joins("JOIN pm_impact_items i ON d.id=i.decision_id").Where("i.issue_id=?", issue)
	} else if !hasPM(s.DB, actor, project, project, "project.read") {
		return []PMDecisionView{}, nil
	}
	var ds []domain.PMImpactDecision
	err := q.Where("d.project_id=?", project).Order("d.revision DESC").Find(&ds).Error
	if err != nil {
		return nil, err
	}
	views := []PMDecisionView{}
	for _, d := range ds {
		var c domain.PMCoordinationCheck
		if err := s.DB.Take(&c, "id=?", d.CheckID).Error; err != nil {
			return nil, err
		}
		if !impactReadable(s.DB, actor, c) {
			continue
		}
		var items []domain.PMImpactItem
		if err := s.DB.Where("decision_id=?", d.ID).Order("issue_id").Find(&items).Error; err != nil {
			return nil, err
		}
		state := "ready_for_review"
		for _, it := range items {
			if it.State != "validated" && it.State != "exempted" {
				state = "adapting"
			}
		}
		current, err := impactCurrent(s.DB, c)
		if err != nil {
			return nil, err
		}
		if !current {
			state = "needs_recheck"
		}
		if state == "ready_for_review" {
			var b domain.PMFixedReview
			err := s.DB.Where("decision_id=?", d.ID).Order("revision DESC").Limit(1).Find(&b).Error
			if err != nil {
				return nil, err
			}
			if b.ID != "" {
				var closed int64
				if err := s.DB.Model(&domain.PMReviewAction{}).Where("bundle_id=? AND kind='close' AND state='closed'", b.ID).Count(&closed).Error; err != nil {
					return nil, err
				}
				if closed > 0 {
					state = "closed"
				}
			}
		}
		views = append(views, PMDecisionView{d, items, state})
	}
	return views, nil
}

func (r *PMRepo) ProjectDelivery(actor, project string) (any, error) {
	return r.ReadSnapshot(func(s *PMRepo) (any, error) {
		if !hasPM(s.DB, actor, project, project, "project.read") {
			return nil, pmNotFound
		}
		var p domain.PMProject
		if err := s.DB.Take(&p, "project_id=?", project).Error; err != nil {
			return nil, err
		}
		plans, err := s.impactPlans(actor, project, "")
		if err != nil {
			return nil, err
		}
		return map[string]any{"plans": plans, "revision": p.Revision, "can_review": hasPM(s.DB, actor, project, project, "rule.decide") && hasPM(s.DB, actor, project, project, "coordination.review")}, nil
	})
}
