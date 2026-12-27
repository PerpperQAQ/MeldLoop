package repo

import (
	"agentflow/internal/reviewbundle"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"time"

	_ "github.com/glebarez/go-sqlite" // read-only desktop materializations
	"github.com/google/uuid"
)

// The operator publishes a private materialization at <root>/<backup ID>/.
// Only the coordination record is exposed to members, never the SQLite or Git files.
func desktopHistoryFile(root, project string) string {
	namespace := uuid.MustParse("90ec5336-b26a-4fbc-90e8-488b350cb233")
	return filepath.Join(root, uuid.NewSHA1(namespace, []byte(project)).String(), "coordination.sqlite")
}
func DesktopHistoryAvailable(root, project string) bool {
	if root == "" {
		return false
	}
	info, err := os.Lstat(desktopHistoryFile(root, project))
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0077 == 0
}

type CoordinationHistory struct {
	Checks           []CoordinationWatch  `json:"checks"`
	Members          []CoordinationMember `json:"members"`
	VerifiedAt       time.Time            `json:"verifiedAt"`
	AuthorityVersion string               `json:"authorityVersion"`
}

func (r *WorkbenchCoordinationRepo) History(ctx context.Context, root, project string, actor int64, login string) (h CoordinationHistory, err error) {
	if !DesktopHistoryAvailable(root, project) {
		return h, ErrCoordAccess
	}
	file, err := filepath.Abs(desktopHistoryFile(root, project))
	if err != nil {
		return h, err
	}
	uri := url.URL{Scheme: "file", Path: file, RawQuery: "mode=ro&immutable=1"}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return h, err
	}
	defer db.Close()
	var allowed int
	// Check historical membership, and bind both the exact project and the original identity.
	err = db.QueryRowContext(ctx, `SELECT count(*) FROM projects p JOIN users u ON u.id=? AND u.login=?
 WHERE p.id=? AND (p.owner=u.id OR EXISTS (SELECT 1 FROM members m WHERE m.project=p.id AND m.user=u.id AND m.role IN ('member','maintainer','viewer')))`, actor, login, project).Scan(&allowed)
	if err != nil {
		return h, err
	}
	if allowed != 1 {
		return h, ErrCoordAccess
	}
	rows, err := db.QueryContext(ctx, `SELECT id,left_issue,right_issue,state,sources,result,decision,digest,updated FROM checks WHERE project=? ORDER BY rowid DESC`, project)
	if err != nil {
		return h, err
	}
	defer rows.Close()
	var history []CoordinationWatch
	for rows.Next() {
		var w CoordinationWatch
		var sources, result, decision, updated string
		var digest sql.NullString
		if err = rows.Scan(&w.ID, &w.LeftIssue, &w.RightIssue, &w.State, &sources, &result, &decision, &digest, &updated); err != nil {
			return h, err
		}
		w.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated)
		if err != nil {
			return h, err
		}
		w.ProjectID = project
		w.SourceDigest = digest.String
		w.Sources = json.RawMessage(sources)
		w.Result = json.RawMessage(result)
		w.Decision = json.RawMessage(decision)
		history = append(history, w)
	}
	if err = rows.Err(); err != nil {
		return h, err
	}
	// Reuse the current desktop authorization and its single transaction. Limit the
	// historical view to checks and issues visible in the live desk at read time.
	live, err := r.Desk(project, actor)
	if err != nil {
		return h, err
	}
	issues := map[string]bool{}
	for _, issue := range live.Issues {
		issues[issue.ID] = true
	}
	checks := map[string]CoordinationWatch{}
	for _, check := range live.Checks {
		checks[check.ID] = check
	}
	h.Checks = []CoordinationWatch{}
	for _, old := range history {
		current, ok := checks[old.ID]
		if !ok || current.ProjectID != project || current.LeftIssue != old.LeftIssue || current.RightIssue != old.RightIssue || !issues[old.LeftIssue] || !issues[old.RightIssue] {
			continue
		}
		if old.visibleWith(issues) {
			h.Checks = append(h.Checks, old)
		}
	}
	// Fingerprint the live authorization/visibility inputs for operator readback.
	// Desk orders each collection, so repeated reads of the same inputs agree.
	payload, err := json.Marshal(struct {
		Project string
		Actor   int64
		Desk    CoordinationDesk
	}{project, actor, live})
	if err != nil {
		return h, err
	}
	h.AuthorityVersion = fmt.Sprintf("%x", sha256.Sum256(payload))
	h.Members = live.Members
	h.VerifiedAt = time.Now().UTC()
	return h, nil
}

// HistoryReview resolves a closure only through a currently visible historical check.
// Member responses contain check names and outcomes, not raw build logs or files.
func (r *WorkbenchCoordinationRepo) HistoryReview(ctx context.Context, root, project, check string, actor int64, login string) ([]reviewbundle.Validation, error) {
	view, err := r.History(ctx, root, project, actor, login)
	if err != nil {
		return nil, err
	}
	for _, w := range view.Checks {
		if w.ID != check || w.State != "closed" {
			continue
		}
		var d CoordinationDecision
		if err := json.Unmarshal(w.Decision, &d); err != nil || d.Closure == nil {
			return nil, ErrCoordEvidence
		}
		reg := reviewbundle.Registry(filepath.Join(filepath.Dir(desktopHistoryFile(root, project)), "review-registry"))
		m, err := reg.Load(d.Closure.Bundle)
		if err != nil || m.Components.Project != project || m.Components.Decision != check || m.Components.Revision != 1 || m.Components.Main != d.Closure.Main || !maps.Equal(m.Components.Commits, d.Closure.Commits) {
			return nil, ErrCoordEvidence
		}
		var sources []CoordinationSource
		if err := json.Unmarshal(w.Sources, &sources); err != nil || len(sources) != 2 || !m.Components.MatchesRules(sources[0].Ref, sources[1].Ref) {
			return nil, ErrCoordEvidence
		}
		required := map[string]bool{"fullstack": true}
		for _, task := range d.Tasks {
			required["task/"+task.IssueID] = true
		}
		for _, item := range m.Checks {
			if item.State != "passed" {
				return nil, ErrCoordEvidence
			}
			delete(required, item.Name)
		}
		if len(required) != 0 {
			return nil, ErrCoordEvidence
		}
		return m.Checks, nil
	}
	return nil, ErrCoordAccess
}
