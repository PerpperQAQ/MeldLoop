package repo

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"agentflow/internal/domain"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

func currentRule(tx *gorm.DB, project, scope, name string) (domain.PMRuleVersion, error) {
	var rule domain.PMRuleVersion
	err := tx.Where("project_id = ? AND scope_id = ? AND name = ? AND state = 'effective'", project, scope, name).First(&rule).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.PMRuleVersion{}, nil
	}
	return rule, err
}

func proposeRule(tx *gorm.DB, actor, project string, req PMMutation) (string, error) {
	scope := req.Resource
	if scope == "" {
		scope = project
	}
	if scope != project {
		var profile domain.PMTaskProfile
		if err := tx.First(&profile, "issue_id = ? AND project_id = ?", scope, project).Error; err != nil {
			return "", pmNotFound
		}
		if err := requirePM(tx, actor, project, scope, "task.read"); err != nil {
			return "", err
		}
	}
	name, body := strings.TrimSpace(req.Name), strings.TrimSpace(req.Text)
	if name == "" || len(name) > 128 || body == "" || len(body) > 4000 {
		return "", pmError(422, "INVALID_RULE")
	}
	previous, err := currentRule(tx, project, scope, name)
	if err != nil {
		return "", err
	}
	row := domain.PMRuleVersion{ID: uuid.NewString(), ProjectID: project, ScopeID: scope, Name: name, Body: body, Version: previous.Version + 1, PreviousID: previous.ID, AuthorID: actor, State: "candidate", CreatedAt: time.Now().UTC()}
	return row.ID, tx.Create(&row).Error
}

func confirmRule(tx *gorm.DB, actor string, candidate domain.PMRuleVersion, ref string) (string, error) {
	if ref != candidate.ID || candidate.State != "candidate" {
		return "", pmError(409, "RULE_CANDIDATE_CHANGED")
	}
	if candidate.ScopeID != candidate.ProjectID {
		if err := requirePM(tx, actor, candidate.ProjectID, candidate.ScopeID, "task.read"); err != nil {
			return "", err
		}
	}
	prev, err := currentRule(tx, candidate.ProjectID, candidate.ScopeID, candidate.Name)
	if err != nil {
		return "", err
	}
	if prev.ID != candidate.PreviousID {
		return "", pmError(409, "RULE_PREDECESSOR_CHANGED")
	}
	if prev.ID != "" {
		if err := tx.Model(&prev).Update("state", "superseded").Error; err != nil {
			return "", err
		}
	}
	res := tx.Model(&candidate).Where("state = 'candidate'").Updates(map[string]any{"state": "effective", "confirmed_by": actor})
	if res.Error != nil {
		return "", res.Error
	}
	if res.RowsAffected != 1 {
		return "", pmError(409, "RULE_CANDIDATE_CHANGED")
	}
	return candidate.ID, nil
}

func writeBrief(tx *gorm.DB, actor string, profile domain.PMTaskProfile, req PMMutation) (string, error) {
	if len(req.Acceptance) > 4000 || len(req.SourceRefs) > 16 {
		return "", pmError(422, "INVALID_TASK_BRIEF")
	}
	refs := append([]string{}, req.SourceRefs...)
	sort.Strings(refs)
	for i, id := range refs {
		if id == profile.IssueID || (i > 0 && refs[i-1] == id) {
			return "", pmError(422, "INVALID_SOURCE_REF")
		}
		source, err := (&PMRepo{deps: &deps{DB: tx}}).Issue(actor, id)
		if err != nil || source.ProjectID != profile.ProjectID {
			return "", pmNotFound
		}
	}
	raw, err := json.Marshal(refs)
	if err != nil {
		return "", err
	}
	brief := domain.PMTaskBrief{IssueID: profile.IssueID, Acceptance: strings.TrimSpace(req.Acceptance), SourceRefs: string(raw)}
	return profile.IssueID, tx.Save(&brief).Error
}

func (r *PMRepo) contextPlan(actor, issue string) (domain.PMContextPlan, error) {
	var plan domain.PMContextPlan
	target, err := r.Issue(actor, issue)
	if err != nil {
		return plan, err
	}
	var project domain.PMProject
	var base projectRow
	if err = r.DB.First(&project, "project_id = ?", target.ProjectID).Error; err != nil {
		return plan, err
	}
	if err = r.DB.Select("name").First(&base, "id = ?", target.ProjectID).Error; err != nil {
		return plan, err
	}
	in := domain.PMContextInput{ProjectID: target.ProjectID, ProjectName: base.Name, IssueID: issue, Goal: target.Title, AuthRevision: project.AuthRevision, Rules: []domain.PMRuleVersion{}, Sources: []domain.PMSource{}, Missing: []string{}}
	if err = r.DB.Where("project_id = ? AND scope_id IN ? AND state = 'effective'", project.ProjectID, []string{issue, project.ProjectID}).Order("scope_id,name,id").Find(&in.Rules).Error; err != nil {
		return plan, err
	}
	var brief domain.PMTaskBrief
	err = r.DB.First(&brief, "issue_id = ?", issue).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return plan, err
	}
	if err == nil {
		in.Acceptance = brief.Acceptance
		var refs []string
		if err = json.Unmarshal([]byte(brief.SourceRefs), &refs); err != nil {
			return plan, err
		}
		for _, id := range refs {
			dep, err := r.Issue(actor, id)
			if err != nil {
				if !errors.Is(err, pmNotFound) && !errors.Is(err, pmForbidden) {
					return plan, err
				}
				if len(in.Missing) == 0 {
					in.Missing = append(in.Missing, "dependency_unavailable")
				}
				continue
			}
			if dep.ProjectID != in.ProjectID {
				return plan, pmNotFound
			}
			in.Sources = append(in.Sources, domain.PMSource{IssueID: id, Title: dep.Title})
		}
	}
	if in.Acceptance == "" {
		in.Missing = append(in.Missing, "acceptance")
	}
	if len(in.Rules) == 0 {
		in.Missing = append(in.Missing, "effective_rules")
	}
	if commit := r.workspaceBases[issue]; commit != "" {
		in.BaseCommit = &commit
	}
	if in.BaseCommit == nil {
		in.Missing = append(in.Missing, "base_commit")
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return plan, err
	}
	if len(raw) > 24576 {
		return plan, pmError(422, "TASK_CONTEXT_TOO_LARGE")
	}
	h := sha256.Sum256(raw)
	return domain.PMContextPlan{Input: in, InputHash: hex.EncodeToString(h[:])}, nil
}

func (r *PMRepo) ContextPreview(actor, issue string) (domain.PMContextPlan, error) {
	return r.contextPlan(actor, issue)
}

func (r *PMRepo) saveContext(actor, issue string, refs []string) (string, error) {
	plan, err := r.contextPlan(actor, issue)
	if err != nil {
		return "", err
	}
	// Requested references are assertions about the authorized task inputs.
	for _, ref := range refs {
		found := false
		for _, s := range plan.Input.Sources {
			if s.IssueID == ref {
				found = true
				break
			}
		}
		if !found {
			return "", pmNotFound
		}
	}
	raw, err := json.Marshal(plan.Input)
	if err != nil {
		return "", err
	}
	row := domain.PMTaskContext{ID: uuid.NewString(), IssueID: issue, ProjectID: plan.Input.ProjectID, InputHash: plan.InputHash, Payload: string(raw), CreatedAt: time.Now().UTC()}
	return row.ID, r.DB.Create(&row).Error
}

func (r *PMRepo) ResolveTaskContext(actor, issue, id string) (domain.PMContextPlan, error) {
	var result domain.PMContextPlan
	_, err := r.ReadSnapshot(func(s *PMRepo) (any, error) {
		plan, err := s.contextPlan(actor, issue)
		if err != nil {
			return nil, err
		}
		if id == "" {
			return nil, pmError(422, "CONTEXT_ID_REQUIRED")
		}
		var row domain.PMTaskContext
		if s.DB.First(&row, "id = ? AND issue_id = ?", id, issue).Error != nil {
			return nil, pmNotFound
		}
		if row.InputHash != plan.InputHash {
			return nil, pmError(409, "TASK_CONTEXT_STALE")
		}
		plan.ID = id
		result = plan
		return nil, nil
	})
	return result, err
}

// Unbound legacy tasks retain their old command format until the project has
// published applicable rules, configured a brief or prepared its first plan.
func (r *PMRepo) TaskContextRequired(issue string) (bool, error) {
	var needed bool
	err := r.DB.Raw(`SELECT EXISTS(SELECT 1 FROM pm_task_briefs WHERE issue_id=?) OR
 EXISTS(SELECT 1 FROM pm_task_contexts WHERE issue_id=?) OR
 EXISTS(SELECT 1 FROM pm_rule_versions v JOIN pm_task_profiles t ON v.project_id=t.project_id
 WHERE t.issue_id=? AND v.scope_id IN(t.issue_id,t.project_id) AND v.state='effective')`, issue, issue, issue).Scan(&needed).Error
	return needed, err
}

// StoredTaskContext reads the original plan, including superseded versions.
func (r *PMRepo) StoredTaskContext(actor, issue, id string) (domain.PMContextPlan, error) {
	var plan domain.PMContextPlan
	_, err := r.ReadSnapshot(func(s *PMRepo) (any, error) {
		if _, err := s.Issue(actor, issue); err != nil {
			return nil, err
		}
		var row domain.PMTaskContext
		if err := s.DB.First(&row, "id = ? AND issue_id = ?", id, issue).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil, pmNotFound
			}
			return nil, err
		}
		if err := json.Unmarshal([]byte(row.Payload), &plan.Input); err != nil {
			return nil, err
		}
		for _, src := range plan.Input.Sources {
			if _, err := s.Issue(actor, src.IssueID); err != nil {
				return nil, err
			}
		}
		sum := sha256.Sum256([]byte(row.Payload))
		if hex.EncodeToString(sum[:]) != row.InputHash {
			return nil, pmError(409, "CONTEXT_DIGEST_MISMATCH")
		}
		plan.ID = id
		plan.InputHash = row.InputHash
		return nil, nil
	})
	return plan, err
}
func (r *PMRepo) CheckContextSources(actor, issue, id string) error {
	_, err := r.StoredTaskContext(actor, issue, id)
	return err
}

func (r *PMRepo) TaskRules(actor, issue string) ([]domain.PMRuleVersion, error) {
	task, err := r.Issue(actor, issue)
	if err != nil {
		return nil, err
	}
	if err = requirePM(r.DB, actor, task.ProjectID, task.ProjectID, "rule.decide"); err != nil {
		return nil, err
	}
	var rows []domain.PMRuleVersion
	err = r.DB.Where("project_id = ? AND scope_id IN ? AND state = 'candidate'", task.ProjectID, []string{issue, task.ProjectID}).Order("created_at,id").Find(&rows).Error
	return rows, err
}
