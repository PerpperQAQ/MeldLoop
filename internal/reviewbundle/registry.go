// Package reviewbundle reads release evidence produced by a trusted local build worker.
// An HTTP caller can select an object ID, never a filesystem path or upstream URL.
package reviewbundle

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const MaxBlob = 8 << 20

var ErrEvidence = errors.New("invalid or unavailable review evidence")

type Components struct {
	Project    string            `json:"project"`
	Decision   string            `json:"decision"`
	Revision   uint64            `json:"revision"`
	Repository string            `json:"repository"`
	Main       string            `json:"main_commit"`
	Commits    map[string]string `json:"task_commits"`
	Rules      []string          `json:"rule_refs"`
	Instance   string            `json:"instance"`
	// Each artifact is content-addressed, including the actual environment description.
	Files map[string]string `json:"files"`
}

// Rule references identify the source including its issue ID. Build workers may
// order the pair canonically even when the reviewer selected it in reverse.
func (c Components) MatchesRules(left, right string) bool {
	return len(c.Rules) == 2 && ((c.Rules[0] == left && c.Rules[1] == right) ||
		(c.Rules[0] == right && c.Rules[1] == left))
}

type Validation struct {
	Name  string `json:"name"`
	Stack string `json:"stack"`
	State string `json:"state"`
	Log   string `json:"log"`
}
type Manifest struct {
	Components Components   `json:"components"`
	Checks     []Validation `json:"checks"`
	Page       string       `json:"page_snapshot"`
	Response   string       `json:"api_response"`
}
type Registry string

func Digest(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }
func IsDigest(value string) bool {
	if len(value) != 64 || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}
func (r Registry) read(folder, id string, limit int64) ([]byte, error) {
	if r == "" || !IsDigest(id) {
		return nil, ErrEvidence
	}
	file, err := os.Open(filepath.Join(string(r), folder, id))
	if err != nil {
		return nil, ErrEvidence
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || int64(len(data)) > limit || len(data) == 0 || Digest(data) != id {
		return nil, ErrEvidence
	}
	return data, nil
}
func (r Registry) Blob(id string) ([]byte, error) { return r.read("blobs", id, MaxBlob) }
func (m Manifest) Stack() string                  { raw, _ := json.Marshal(m.Components); return Digest(raw) }
func (r Registry) Load(id string) (Manifest, error) {
	var m Manifest
	raw, err := r.read("manifests", id, 65536)
	if err != nil {
		return m, err
	}
	if json.Unmarshal(raw, &m) != nil {
		return m, ErrEvidence
	}
	c := m.Components
	if c.Project == "" || c.Decision == "" || c.Revision == 0 || c.Instance == "" || c.Repository == "" || len(c.Commits) != 2 || len(c.Rules) != 2 || len(c.Main) != 40 {
		return m, ErrEvidence
	}
	if _, err := hex.DecodeString(c.Main); err != nil {
		return m, ErrEvidence
	}
	if len(c.Files) != 5 || len(m.Checks) > 32 {
		return m, ErrEvidence
	}
	for _, name := range []string{"web", "api", "environment", "migration", "seed"} {
		if _, err := r.Blob(c.Files[name]); err != nil {
			return m, err
		}
	}
	if _, err := r.Blob(m.Page); err != nil {
		return m, err
	}
	response, err := r.Blob(m.Response)
	if err != nil || !json.Valid(response) {
		return m, ErrEvidence
	}
	seen := map[string]bool{}
	for _, check := range m.Checks {
		if check.Name == "" || seen[check.Name] || check.Stack != m.Stack() {
			return m, ErrEvidence
		}
		seen[check.Name] = true
		switch check.State {
		case "passed", "failed", "unknown":
		default:
			return m, ErrEvidence
		}
		if _, err := r.Blob(check.Log); err != nil {
			return m, err
		}
	}
	return m, nil
}

// The trusted build worker publishes a pointer only after sealing the manifest.
func (r Registry) Pending(project, decision string) (string, error) {
	if r == "" {
		return "", ErrEvidence
	}
	name := Digest([]byte(project + "\n" + decision))
	raw, err := os.ReadFile(filepath.Join(string(r), "pending", name))
	if err != nil || !IsDigest(strings.TrimSpace(string(raw))) {
		return "", ErrEvidence
	}
	return strings.TrimSpace(string(raw)), nil
}
