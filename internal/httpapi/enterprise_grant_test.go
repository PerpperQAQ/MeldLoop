package httpapi

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDesktopReportReaderPinsBothIdentityFields(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "grant.json")
	if desktopReportReader(path, 1, "admin") {
		t.Fatal("missing grant")
	}
	if err := os.WriteFile(path, []byte(`{"version":1,"userId":1,"login":"admin"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if !desktopReportReader(path, 1, "admin") || desktopReportReader(path, 2, "admin") || desktopReportReader(path, 1, "other") {
		t.Fatal("wrong identity matching")
	}
	link := filepath.Join(dir, "alias")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if desktopReportReader(link, 1, "admin") {
		t.Fatal("symlink grant")
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if desktopReportReader(path, 1, "admin") {
		t.Fatal("unprotected file")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if desktopReportReader(path, 1, "admin") {
		t.Fatal("revoked grant")
	}
}
