package repo

import (
	"strings"
	"testing"

	"agentflow/internal/domain"
)

func TestWorkbenchCoordinationCredentialStorage(t *testing.T) {
	t.Setenv("MELDLOOP_CREDENTIAL_SECRET_FILE", "")
	t.Setenv("AGENTFLOW_SESSION_SECRET", strings.Repeat("A", 32))
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, login := range []string{"keeper", "neighbour"} {
		if err := s.PutUser(domain.User{LoginName: login}); err != nil {
			t.Fatal(err)
		}
	}
	owner, _ := s.UserByLoginName("keeper")
	other, _ := s.UserByLoginName("neighbour")
	const key = "test-owner-model-credential"
	set := func() {
		t.Helper()
		if err := s.SaveCoordinationConnection(owner.ID, domain.LegacyCoordinationRoute(), key, false); err != nil {
			t.Fatal(err)
		}
	}
	sealed := func() string {
		t.Helper()
		var value string
		if err := s.DB.Table("user_configs").Select("coordination_key_sealed").Where("user_id=?", owner.ID).Scan(&value).Error; err != nil {
			t.Fatal(err)
		}
		return value
	}
	set()
	first := sealed()
	set()
	second := sealed()
	if first == second || strings.Contains(second, key) || second == "" {
		t.Fatal("credential was not independently sealed")
	}
	if _, err = s.UpdateUserCredentials(owner.ID, UserCredentialUpdate{CodexAPIKey: "other-engine"}); err != nil {
		t.Fatal(err)
	}
	owner.ChineseName = "Renamed"
	if err = s.PutUser(owner); err != nil {
		t.Fatal(err)
	}
	if value, err := s.CoordinationKey(owner.ID, domain.LegacyCoordinationRoute()); err != nil || value != key {
		t.Fatal("profile change lost credential")
	}
	// Existing installations have the sealed key without model metadata.
	if err = s.DB.Table("user_configs").Where("user_id=?", owner.ID).Updates(map[string]any{"coordination_provider": nil, "coordination_model": nil}).Error; err != nil {
		t.Fatal(err)
	}
	legacy := domain.LegacyCoordinationRoute()
	current, ok := s.User(owner.ID)
	if !ok || current.CoordinationRoute == nil || *current.CoordinationRoute != legacy {
		t.Fatal("legacy route was not restored")
	}
	if value, err := s.CoordinationKey(owner.ID, legacy); err != nil || value != key {
		t.Fatal("original key could not be read at its authorized destination")
	}
	openai := domain.CoordinationRoute{Provider: "openai", Model: "fixture"}
	if err = s.SaveCoordinationConnection(owner.ID, openai, "", false); err == nil {
		t.Fatal("previous provider's key reused")
	}
	if _, err = s.CoordinationKey(owner.ID, openai); err != ErrCoordRouteChanged {
		t.Fatal("unexpected credentials returned for another model")
	}
	renamed := legacy
	renamed.Model = "another-model"
	if err = s.SaveCoordinationConnection(owner.ID, renamed, "", false); err != nil {
		t.Fatal(err)
	}
	if value, err := s.CoordinationKey(owner.ID, renamed); err != nil || value != key {
		t.Fatal("same-provider model change lost its key")
	}
	if err = s.SaveCoordinationConnection(owner.ID, legacy, "", false); err != nil {
		t.Fatal(err)
	}
	if err = s.SaveCoordinationConnection(other.ID, domain.LegacyCoordinationRoute(), "different", false); err != nil {
		t.Fatal(err)
	}
	if err = s.DB.Table("user_configs").Where("user_id=?", other.ID).Update("coordination_key_sealed", second).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.CoordinationKey(other.ID, domain.LegacyCoordinationRoute()); err == nil {
		t.Fatal("ciphertext accepted for wrong account")
	}
	t.Setenv("AGENTFLOW_SESSION_SECRET", strings.Repeat("B", 32))
	if _, err := s.CoordinationKey(owner.ID, domain.LegacyCoordinationRoute()); err == nil {
		t.Fatal("wrong installation key accepted")
	}
	if err = s.SaveCoordinationConnection(owner.ID, domain.CoordinationRoute{}, "", true); err != nil {
		t.Fatal(err)
	}
	u, ok := s.User(owner.ID)
	if !ok || u.CoordinationAPIKeyConfigured {
		t.Fatal("removal not reflected in directory")
	}
}
