package runtime

import (
	"agentflow/internal/domain"
	"context"
	"errors"
	"path/filepath"
	"testing"
)

type lfpDenyAuthority struct{}

func (lfpDenyAuthority) Admission(string) (domain.PMAdmission, error) {
	return domain.PMAdmission{}, errors.New("denied")
}
func (lfpDenyAuthority) AdmissionRecord(string) (domain.PMAdmission, error) {
	return domain.PMAdmission{}, errors.New("denied")
}
func (lfpDenyAuthority) TransitionAdmission(string, string, string, string) error {
	return errors.New("denied")
}
func TestLFP02BoundaryCapabilities(t *testing.T) {
	b, e := NewLFPBoundary(LFPBoundaryConfig{Root: lfpCanonical(t), Docker: "/usr/local/bin/docker", Image: LFPTaskImage, Policy: LFPPolicy}, lfpDenyAuthority{})
	if e != nil {
		t.Fatal(e)
	}
	c := b.Capabilities()
	if c.Native || !c.InternalCommand || len(c.Disabled) < 9 || len(c.PolicyHash) != 64 {
		t.Fatal(c)
	}
	if _, e = b.Prepare(context.Background(), "00000000-0000-0000-0000-000000000001", LFPCommandSpec{Argv: []string{"sh"}, Entrypoint: "native-codex"}); !errors.Is(e, ErrLFPUnsupported) {
		t.Fatal(e)
	}
}
func TestLFP02NoLocalFallback(t *testing.T) {
	root := lfpCanonical(t)
	for _, c := range []LFPBoundaryConfig{{root, "/usr/local/bin/docker", "latest", LFPPolicy}, {root, "docker", LFPTaskImage, LFPPolicy}, {root, "/usr/local/bin/docker", LFPTaskImage, "unknown"}} {
		if _, e := NewLFPBoundary(c, lfpDenyAuthority{}); e == nil {
			t.Fatal("invalid boundary accepted")
		}
	}
	b, e := NewLFPBoundary(LFPBoundaryConfig{Root: root, Docker: filepath.Join(root, "no-docker"), Image: LFPTaskImage, Policy: LFPPolicy}, lfpDenyAuthority{})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = b.Prepare(context.Background(), "00000000-0000-0000-0000-000000000001", LFPCommandSpec{Argv: []string{"sh", "-c", "exit 0"}, Entrypoint: "internal-command"}); e == nil {
		t.Fatal("unauthorized command fell back")
	}
}

func lfpCanonical(t *testing.T) string {
	p, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	return p
}
