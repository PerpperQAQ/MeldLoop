package reviewbundle

import (
	"encoding/hex"
	"fmt"
	"regexp"
	"time"
)

// HostedDelivery is an operator-imported snapshot of a verified GitHub staging release.
// It accompanies one immutable review and does not authorize a deployment.
type HostedDelivery struct {
	Bundle         string    `json:"bundle"`
	Repository     string    `json:"repository"`
	PR             int64     `json:"pr"`
	Commit         string    `json:"commit"`
	CI             int64     `json:"ci"`
	Staging        int64     `json:"staging"`
	Deployment     int64     `json:"deployment"`
	Environment    string    `json:"environment"`
	Tag            string    `json:"tag"`
	ArtifactSHA256 string    `json:"artifact_sha256"`
	RecordedAt     time.Time `json:"recorded_at"`
}

var hostedRepository = regexp.MustCompile(`^[a-zA-Z0-9-]+/[a-zA-Z0-9_][a-zA-Z0-9._-]*$`)

func (d HostedDelivery) Validate() error {
	_, err := hex.DecodeString(d.Commit)
	if !IsDigest(d.Bundle) || !IsDigest(d.ArtifactSHA256) || len(d.Commit) != 40 || err != nil ||
		!hostedRepository.MatchString(d.Repository) || d.PR < 1 || d.CI < 1 || d.Staging < 1 ||
		d.Deployment < 1 || d.Tag == "" || d.Tag == "." || d.Tag == ".." || d.Environment == "" || d.RecordedAt.IsZero() {
		return fmt.Errorf("invalid hosted delivery record")
	}
	return nil
}
