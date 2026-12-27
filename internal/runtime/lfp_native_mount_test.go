package runtime

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLFP02ConfigMountTarget(t *testing.T) {
	home := t.TempDir()
	target := filepath.Join(home, "config.toml")
	if err := prepareLFPConfigMount(home); err != nil {
		t.Fatal(err)
	}
	checkpoint := filepath.Join(t.TempDir(), "native")
	for i := 0; i < 2; i++ {
		if err := lfpCopyTree(home, checkpoint); err != nil {
			t.Fatal("prepared mount must support checkpoint reconciliation", err)
		}
	}
	info, err := os.Lstat(target)
	if err != nil || !info.Mode().IsRegular() || info.Size() != 0 {
		t.Fatal("mount destination was not prepared")
	}
	// Reopening a retained native checkpoint must preserve its files.
	if err := prepareLFPConfigMount(home); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "protected")
	if err := os.WriteFile(outside, []byte("unchanged"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, target); err != nil {
		t.Fatal(err)
	}
	if err := prepareLFPConfigMount(home); err == nil {
		t.Fatal("symlink mount target accepted")
	}
	if b, _ := os.ReadFile(outside); string(b) != "unchanged" {
		t.Fatal("symlink target modified")
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	if err := prepareLFPConfigMount(home); err == nil {
		t.Fatal("directory mount target accepted")
	}
}
