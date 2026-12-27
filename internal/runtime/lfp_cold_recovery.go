package runtime

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// A cold host has no old container objects. Only a previously settled writer
// can use this path; an inconclusive inspect or unavailable daemon is not proof
// that those objects are gone. The caller still verifies the checkpoint.
func (s *LFPExecutionService) settledObjectsAbsent(ctx context.Context, r LFPExecutionRecord, tools *LFPToolDockerExecutor) bool {
	a := r.Admission
	model := r.Model
	if !r.Contained || r.Unknown || a.State != "isolated" || !lfpID.MatchString(a.ID) ||
		model.AdmissionID != a.ID || model.State != "stopped" || model.PolicyHash != s.transport.policy ||
		model.Name != "ainative-lfv2-lfp02-model-"+a.ID || !completeContainerID(model.ID) {
		return false
	}
	db, err := s.authority.AdmissionRecord(a.ID)
	if err != nil || db.State != "isolated" || db.ProjectID != a.ProjectID || db.IssueID != a.IssueID ||
		db.Generation != a.Generation || db.SubjectID != a.SubjectID || db.ConnectionID != a.ConnectionID || db.ID != a.ID {
		return false
	}
	ids := map[string]bool{model.ID: true}
	names := map[string]bool{model.Name: true}
	dir := filepath.Join(s.config.Root, "tools", "journal")
	files, err := filepath.Glob(filepath.Join(dir, a.ID+"-*.json"))
	if err != nil {
		return false
	}
	for _, file := range append(files, filepath.Join(dir, a.ID+".json")) {
		var tool LFPToolContainer
		data, err := os.ReadFile(file)
		if err != nil || json.Unmarshal(data, &tool) != nil || tool.AdmissionID != a.ID || tools.supervisorPaths[tool.PolicyHash] == "" || tool.Pending {
			return false
		}
		if tool.State == "isolated_empty" && tool.ContainerID == "" && tool.Name == "" {
			continue
		}
		if tool.State != "isolated" || !completeContainerID(tool.ContainerID) || !lfpID.MatchString(tool.SessionID) || tool.Name != "ainative-lfv2-lfp02-tool-"+tool.SessionID {
			return false
		}
		ids[tool.ContainerID] = true
		names[tool.Name] = true
	}
	data, err := s.transport.dockerCall(ctx, "ps", "-a", "--no-trunc", "--format", `{{.ID}}|{{.Names}}|{{.Label "ainative.lfv2.admission"}}`)
	if err != nil {
		return false
	}
	return absentFromInventory(string(data), a.ID, ids, names)
}

func completeContainerID(id string) bool {
	_, err := hex.DecodeString(id)
	return len(id) == 64 && err == nil
}

func absentFromInventory(inventory, admission string, ids, names map[string]bool) bool {
	for _, line := range strings.Split(strings.TrimSpace(inventory), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Split(line, "|")
		if len(fields) != 3 || !completeContainerID(fields[0]) || fields[1] == "" ||
			ids[fields[0]] || names[fields[1]] || fields[2] == admission {
			return false
		}
	}
	return true
}
