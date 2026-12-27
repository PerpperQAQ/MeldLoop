package reviewbundle

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTwoSourceRuleReferences(t *testing.T) {
	pair := Components{Rules: []string{"a", "z"}}
	if !pair.MatchesRules("z", "a") || !pair.MatchesRules("a", "z") {
		t.Fatal("worker ordering changed the matched source versions")
	}
	for _, rules := range [][]string{nil, {"z"}, {"z", "z"}, {"a", "changed"}, {"a", "z", "extra"}} {
		if (Components{Rules: rules}).MatchesRules("z", "a") {
			t.Fatalf("accepted different source versions %v", rules)
		}
	}
}

func TestLFP07BundleEvidenceBinding(t *testing.T) {
	root := t.TempDir()
	put := func(dir string, b []byte) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
		id := Digest(b)
		if err := os.WriteFile(filepath.Join(root, dir, id), b, 0600); err != nil {
			t.Fatal(err)
		}
		return id
	}
	blob := put("blobs", []byte("build"))
	response := put("blobs", []byte("{}"))
	m := Manifest{Components: Components{Project: "p", Repository: "fixture", Decision: "d", Revision: 1, Main: strings.Repeat("0", 40), Commits: map[string]string{"api": strings.Repeat("1", 40), "web": strings.Repeat("2", 40)}, Rules: []string{"left", "right"}, Instance: "fixture", Files: map[string]string{"web": blob, "api": blob, "migration": blob, "environment": blob, "seed": blob}}, Page: blob, Response: response}
	m.Checks = []Validation{{Name: "fullstack", Stack: m.Stack(), State: "passed", Log: blob}}
	load := func() (Manifest, error) {
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return Registry(root).Load(put("manifests", raw))
	}
	if _, err := load(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"environment", "web", "api", "migration", "seed"} {
		t.Run(name, func(t *testing.T) {
			m.Components.Files[name] = response
			defer func() { m.Components.Files[name] = blob }()
			if _, err := load(); err == nil {
				t.Fatal("old check accepted after changing", name)
			}
		})
	}
	m.Response = blob
	if _, err := load(); err == nil {
		t.Fatal("invalid JSON response accepted")
	}
	if _, err := Registry(root).Load("../outside"); err == nil {
		t.Fatal("invalid object ID accepted")
	}
}

func TestLFP07DevelopmentPreview(t *testing.T) {
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" || r.Header.Get("X-Preview-Token") != strings.Repeat("a", 32) {
			t.Error("invalid preview request")
		}
		w.Write([]byte(`{"page":"<p>booking</p>","response":{"seconds":180}}`))
	}))
	defer good.Close()
	redirect := httptest.NewServer(http.RedirectHandler(good.URL, http.StatusFound))
	defer redirect.Close()
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte(strings.Repeat("a", 32)), 0600); err != nil {
		t.Fatal(err)
	}
	s := DevSources{"one": {URL: good.URL, TokenFile: tokenFile}, "redirect": {URL: redirect.URL, TokenFile: tokenFile}}
	if p, err := s.Render(context.Background(), "one"); err != nil || p.Page != "<p>booking</p>" {
		t.Fatalf("preview: %v", err)
	}
	for _, key := range []string{"redirect", "missing"} {
		if _, err := s.Render(context.Background(), key); err == nil {
			t.Fatal("unexpected preview", key)
		}
	}
}
