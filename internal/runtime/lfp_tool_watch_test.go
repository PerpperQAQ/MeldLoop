package runtime

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"agentflow/internal/domain"
)

type lfpSlowWatchAuthority struct {
	admission domain.PMAdmission
	delay     time.Duration
	checked   chan struct{}
}

func (a lfpSlowWatchAuthority) AuthorizeTool(ctx context.Context, _ string) (domain.PMAdmission, error) {
	select {
	case <-ctx.Done():
		return domain.PMAdmission{}, ctx.Err()
	case <-time.After(a.delay):
		select {
		case a.checked <- struct{}{}:
		default:
		}
		return a.admission, nil
	}
}

func TestLFP02ToolWatchAuthorityBudget(t *testing.T) {
	for _, unavailable := range []bool{false, true} {
		name := "slow_valid_lookup"
		delay := 400 * time.Millisecond
		if unavailable {
			name, delay = "unresponsive_authority", time.Minute
		}
		t.Run(name, func(t *testing.T) {
			root := lfpCanonical(t)
			if err := os.Chmod(root, 0700); err != nil {
				t.Fatal(err)
			}
			admission := domain.PMAdmission{ID: "00000000-0000-0000-0000-000000000001", State: "running"}
			authority := lfpSlowWatchAuthority{admission: admission, delay: delay, checked: make(chan struct{}, 1)}
			e, err := NewLFPToolDockerExecutor(LFPToolDockerConfig{Root: root, Docker: "/unused-docker", Image: LFPToolImage}, authority)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- e.Watch(ctx, LFPToolBinding{Admission: admission}) }()
			if !unavailable {
				select {
				case <-authority.checked:
				case err := <-done:
					t.Fatalf("valid slow lookup closed the boundary: %v", err)
				case <-time.After(5 * time.Second):
					t.Fatal("authority lookup did not finish")
				}
				if _, err := os.Stat(e.path(admission.ID)); !os.IsNotExist(err) {
					t.Fatal("valid lookup wrote a containment journal", err)
				}
				cancel()
			}
			select {
			case err := <-done:
				want := context.Canceled
				if unavailable {
					want = context.DeadlineExceeded
				}
				if !errors.Is(err, want) {
					t.Fatalf("watch exit: %v, want %v", err, want)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("watch did not fail closed within process-stop budget")
			}
			if !e.stopped[admission.ID] {
				t.Fatal("watch exit allowed later dispatch")
			}
		})
	}
}
