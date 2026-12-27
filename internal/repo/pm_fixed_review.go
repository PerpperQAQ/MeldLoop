package repo

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/reviewbundle"
	"github.com/google/uuid"
)

func (r *PMRepo) SetReviewRegistry(root string) { r.reviews = reviewbundle.Registry(root) }

// SetHostedDeliveries binds release evidence before serving any member requests.
func (r *PMRepo) SetHostedDeliveries(records []reviewbundle.HostedDelivery) error {
	index := make(map[string]reviewbundle.HostedDelivery, len(records))
	for _, record := range records {
		if err := record.Validate(); err != nil {
			return err
		}
		if _, exists := index[record.Bundle]; exists {
			return fmt.Errorf("duplicate hosted delivery bundle")
		}
		index[record.Bundle] = record
	}
	r.hostedDeliveries = index
	return nil
}

func (s *PMRepo) reviewScope(decision string) (domain.PMImpactDecision, domain.PMCoordinationCheck, error) {
	var d domain.PMImpactDecision
	var c domain.PMCoordinationCheck
	if s.DB.Take(&d, "id=?", decision).Error != nil || s.DB.Take(&c, "id=?", d.CheckID).Error != nil {
		return d, c, pmNotFound
	}
	return d, c, nil
}

func (s *PMRepo) checkBundle(d domain.PMImpactDecision, c domain.PMCoordinationCheck, m reviewbundle.Manifest) (string, error) {
	x := m.Components
	if x.Project != d.ProjectID || x.Decision != d.ID || x.Revision != d.Revision || !x.MatchesRules(c.LeftRef, c.RightRef) {
		return "", pmError(422, "BUNDLE_SCOPE_MISMATCH")
	}
	current, err := impactCurrent(s.DB, c)
	if err != nil {
		return "", err
	}
	if !current {
		return "stale", nil
	}
	var items []domain.PMImpactItem
	if err = s.DB.Where("decision_id=?", d.ID).Find(&items).Error; err != nil {
		return "", err
	}
	if len(items) != 2 {
		return "incomplete", nil
	}
	needed := map[string]bool{"fullstack": true}
	for _, i := range items {
		commit := x.Commits[i.IssueID]
		if !hexDigest(commit, 40) {
			return "", pmError(422, "BUNDLE_TASK_MISMATCH")
		}
		if i.State == "exempted" {
			continue
		}
		if i.State != "validated" {
			return "incomplete", nil
		}
		if i.ChangeRef != commit {
			return "stale", nil
		}
		needed[i.RequiredCheck] = true
	}
	state := "passed"
	for _, v := range m.Checks {
		delete(needed, v.Name)
		if v.State == "failed" {
			state = "failed"
		} else if v.State == "unknown" && state != "failed" {
			state = "unknown"
		}
	}
	if len(needed) > 0 && state == "passed" {
		state = "incomplete"
	}
	return state, nil
}

func (s *PMRepo) registerReview(actor string, d domain.PMImpactDecision, c domain.PMCoordinationCheck, id string, rev uint64) (string, error) {
	m, err := s.reviews.Load(id)
	if err != nil {
		return "", pmError(422, "BUNDLE_EVIDENCE_UNAVAILABLE")
	}
	if _, err = s.checkBundle(d, c, m); err != nil {
		return "", err
	}
	var old int64
	if err = s.DB.Model(&domain.PMFixedReview{}).Where("id=?", id).Count(&old).Error; err != nil {
		return "", err
	}
	if old > 0 {
		return "", pmError(409, "BUNDLE_ALREADY_REGISTERED")
	}
	row := domain.PMFixedReview{ID: id, ProjectID: d.ProjectID, DecisionID: d.ID, Revision: rev, CreatedBy: actor, CreatedAt: time.Now().UTC()}
	return id, s.DB.Create(&row).Error
}

type fixedView struct {
	HostedDelivery *reviewbundle.HostedDelivery `json:"hosted_delivery,omitempty"`
	Bundle         domain.PMFixedReview         `json:"bundle"`
	Status         string                       `json:"status"`
	Manifest       *reviewbundle.Manifest       `json:"manifest,omitempty"`
	Actions        []domain.PMReviewAction      `json:"actions"`
	Page           string                       `json:"page,omitempty"`
	Logs           map[string]string            `json:"logs,omitempty"`
	Response       json.RawMessage              `json:"response,omitempty"`
}

func (s *PMRepo) fixedView(b domain.PMFixedReview, d domain.PMImpactDecision, c domain.PMCoordinationCheck, detail bool) (fixedView, error) {
	v := fixedView{Bundle: b, Status: "unavailable", Actions: []domain.PMReviewAction{}}
	if err := s.DB.Where("bundle_id=?", b.ID).Order("revision").Find(&v.Actions).Error; err != nil {
		return v, err
	}
	m, err := s.reviews.Load(b.ID)
	if err != nil {
		return v, nil
	}
	v.Status, err = s.checkBundle(d, c, m)
	if err != nil {
		return v, err
	}
	var latest domain.PMFixedReview
	if err = s.DB.Where("decision_id=?", d.ID).Order("revision DESC").Take(&latest).Error; err != nil {
		return v, err
	}
	if latest.ID != b.ID {
		v.Status = "superseded"
	}
	if detail {
		p, e1 := s.reviews.Blob(m.Page)
		a, e2 := s.reviews.Blob(m.Response)
		if e1 != nil || e2 != nil || !json.Valid(a) {
			return v, pmError(409, "BUNDLE_EVIDENCE_UNAVAILABLE")
		}
		v.Logs = map[string]string{}
		for _, check := range m.Checks {
			raw, e := s.reviews.Blob(check.Log)
			if e != nil {
				return v, pmError(409, "BUNDLE_EVIDENCE_UNAVAILABLE")
			}
			// Display a bounded excerpt; the digest identifies the original, complete log.
			if len(raw) > 4096 {
				raw = raw[:4096]
			}
			v.Logs[check.Name] = string(raw)
		}
		if record, ok := s.hostedDeliveries[b.ID]; ok {
			v.HostedDelivery = &record
		}
		v.Manifest = &m
		v.Page = string(p)
		v.Response = a
	}
	return v, nil
}

func (r *PMRepo) FixedReviews(actor, decision, id string) (any, error) {
	return r.ReadSnapshot(func(s *PMRepo) (any, error) {
		d, c, err := s.reviewScope(decision)
		if err != nil || !impactReadable(s.DB, actor, c) {
			return nil, pmNotFound
		}
		var rows []domain.PMFixedReview
		q := s.DB.Where("decision_id=?", decision)
		if id != "" {
			q = q.Where("id=?", id)
		}
		if err = q.Order("revision DESC").Find(&rows).Error; err != nil {
			return nil, err
		}
		if id != "" && len(rows) == 0 {
			return nil, pmNotFound
		}
		views := []fixedView{}
		for _, row := range rows {
			v, err := s.fixedView(row, d, c, id != "")
			if err != nil {
				return nil, err
			}
			views = append(views, v)
		}
		if id != "" {
			return views[0], nil
		}
		return views, nil
	})
}

type deliveryReceipt struct {
	Bundle   string `json:"bundle"`
	Kind     string `json:"kind"`
	State    string `json:"state"`
	Previous string `json:"previous"`
	Target   string `json:"target"`
	Log      string `json:"log"`
}

func (s *PMRepo) reviewAction(actor string, b domain.PMFixedReview, d domain.PMImpactDecision, c domain.PMCoordinationCheck, req PMMutation, rev uint64) (string, error) {
	v, err := s.fixedView(b, d, c, false)
	if err != nil {
		return "", err
	}
	last := map[string]domain.PMReviewAction{}
	for _, a := range v.Actions {
		last[a.Kind] = a
	}
	kind, state, ref := req.Kind, req.Decision, ""
	var target, receipt, signature string
	bad := pmError(409, "INVALID_REVIEW_TRANSITION")
	switch kind {
	case "review", "close":
		if v.Status != "passed" && !(kind == "review" && state == "changes_requested" && (v.Status == "failed" || v.Status == "incomplete" || v.Status == "unknown")) {
			return "", pmError(409, "CHECKS_NOT_PASSED")
		}
		if last["close"].ID != "" {
			return "", bad
		}
		if kind == "review" {
			if state != "accepted" && state != "changes_requested" || last[kind].State == state {
				return "", bad
			}
		} else if state != "closed" || last["review"].State != "accepted" {
			return "", bad
		}
	case "knowledge":
		if state != "confirmed" || last[kind].ID != "" || last["review"].State != "accepted" || v.Status != "passed" {
			return "", bad
		}
		note := knowledgeNote{Reason: strings.TrimSpace(req.Text), Limits: strings.TrimSpace(req.Acceptance)}
		if note.Reason == "" || note.Limits == "" || len(note.Reason) > 4000 || len(note.Limits) > 4000 {
			return "", pmError(422, "KNOWLEDGE_NOTE_REQUIRED")
		}
		raw, err := json.Marshal(note)
		if err != nil {
			return "", err
		}
		receipt = string(raw)
	case "integration", "release":
		if last["review"].State != "accepted" || last["close"].State != "closed" {
			return "", bad
		}
		if kind == "release" && last["integration"].State != "succeeded" {
			return "", bad
		}
		var proof deliveryReceipt
		key := s.impactVerifiers[d.ProjectID]
		sig, e := base64.StdEncoding.DecodeString(req.Signature)
		if e != nil || len(key) != ed25519.PublicKeySize || !ed25519.Verify(key, []byte(req.Evidence), sig) || json.Unmarshal([]byte(req.Evidence), &proof) != nil || proof.Kind != kind || proof.Bundle != b.ID || proof.State != state || proof.Previous != last[kind].ID || proof.Target == "" || len(proof.Target) > 255 || last[kind].ID != "" && proof.Target != last[kind].Target {
			return "", pmError(422, "INVALID_DELIVERY_RECEIPT")
		}
		if _, err := s.reviews.Blob(proof.Log); err != nil {
			return "", pmError(422, "MISSING_DELIVERY_LOG")
		}
		previous := last[kind].State
		valid := (previous == "" || previous == "failed") && state == "pending" || previous == "pending" && state == "running" || (previous == "running" || previous == "unknown") && (state == "failed" || state == "succeeded" || state == "unknown" && previous != "unknown")
		if !valid {
			return "", bad
		}
		if (state == "pending" || state == "running") && v.Status != "passed" {
			return "", pmError(409, "CHECKS_NOT_PASSED")
		}
		ref = proof.Log
		target, receipt, signature = proof.Target, req.Evidence, req.Signature
	default:
		return "", pmError(422, "UNKNOWN_REVIEW_ACTION")
	}
	row := domain.PMReviewAction{ID: uuid.NewString(), BundleID: b.ID, Kind: kind, State: state, Actor: actor, Revision: rev, EvidenceRef: ref, Receipt: receipt, Signature: signature, Target: target, CreatedAt: time.Now().UTC()}
	return row.ID, s.DB.Create(&row).Error
}

func (r *PMRepo) SetDevSources(sources reviewbundle.DevSources) { r.devSources = sources }

func (r *PMRepo) DevPreview(ctx context.Context, actor, decision string) (any, error) {
	// Stage the render outside a DB transaction, then reauthorize before disclosure.
	check := func(s *PMRepo) (any, error) {
		_, c, err := s.reviewScope(decision)
		if err != nil || !impactReadable(s.DB, actor, c) {
			return nil, pmNotFound
		}
		return nil, nil
	}
	if _, err := r.ReadSnapshot(check); err != nil {
		return nil, err
	}
	if r.devSources[decision].URL == "" {
		return nil, pmNotFound
	}
	preview, err := r.devSources.Render(ctx, decision)
	if err != nil {
		return nil, pmError(503, "PREVIEW_UNAVAILABLE")
	}
	return r.ReadSnapshot(func(s *PMRepo) (any, error) { _, err := check(s); return preview, err })
}
