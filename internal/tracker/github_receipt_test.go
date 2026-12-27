package tracker

import (
	"agentflow/internal/domain"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestS11PullReceiptRecovery(t *testing.T) {
	reads, creates, merges := 0, 0, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/repos/example/repo/pulls":
			reads++
			if r.URL.Query().Get("head") != "example:feature/work" || r.URL.Query().Get("base") != "main" {
				t.Error("lookup lost the source or destination branch")
			}
			switch reads {
			case 1:
				fmt.Fprint(w, "[]")
			case 2:
				w.WriteHeader(http.StatusServiceUnavailable)
			default:
				fmt.Fprintf(w, `[{"number":17,"state":"open","merged":%t,"head":{"ref":"feature/work","sha":"fixed-head"},"base":{"ref":"main"}}]`, merges == 1)
			}
		case r.Method == "POST" && r.URL.Path == "/repos/example/repo/pulls":
			creates++
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"number":`)
		case r.Method == "PUT" && r.URL.Path == "/repos/example/repo/pulls/17/merge":
			merges++
			var payload map[string]string
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload["sha"] != "fixed-head" {
				t.Error("wrong SHA in merge")
			}
			fmt.Fprint(w, `{"merged":true}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	apply := func() (string, error) {
		service := NewService()
		service.githubAPIBase = server.URL
		return service.EnsureAndMergeBranchMR("github:example/repo", "feature/work", "main", "receipt recovery", "")
	}
	for i := 0; i < 2; i++ {
		if _, err := apply(); !errors.Is(err, domain.ErrPullReceiptUnknown) || creates != 1 || merges != 0 {
			t.Fatalf("step %d creates=%d merges=%d err=%v", i, creates, merges, err)
		}
	}
	for i := 0; i < 2; i++ {
		if ref, err := apply(); err != nil || ref != "#17" || creates != 1 || merges != 1 {
			t.Fatalf("step %d ref=%q creates=%d merges=%d err=%v", i+2, ref, creates, merges, err)
		}
	}
	t.Logf("lookups=%d creates=%d merges=%d PR=#17 after restart and lost receipt", reads, creates, merges)
}

func TestGitHubMergeReceiptClassification(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		response string
		unknown  bool
	}{
		{"missing map field", 200, "{}", true}, {"incomplete response", 200, "{", true},
		{"outage", 503, "", true}, {"permission denied", 403, "", false}, {"rejected", 200, `{"merged":false}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" {
					fmt.Fprint(w, `[{"number":2,"state":"open","head":{"ref":"work","sha":"fixed"},"base":{"ref":"main"}}]`)
					return
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.response)
			}))
			defer srv.Close()
			s := NewService()
			s.githubAPIBase = srv.URL
			_, err := s.EnsureAndMergeBranchMR("github:example/repo", "work", "main", "", "")
			if err == nil || errors.Is(err, domain.ErrPullReceiptUnknown) != tc.unknown {
				t.Fatalf("unexpected receipt: %v", err)
			}
		})
	}
}
