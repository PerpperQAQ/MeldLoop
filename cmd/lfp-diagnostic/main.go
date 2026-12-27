// Explicit, default-off operator entrypoint. Never called by service startup.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"syscall"

	rt "agentflow/internal/runtime"
)

func privateRead(path string) ([]byte, error) {
	fi, e := os.Lstat(path)
	if e != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0600 {
		return nil, fmt.Errorf("private regular file required")
	}
	f, e := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	b, e := io.ReadAll(io.LimitReader(f, 65537))
	if e != nil || len(b) > 65536 || len(b) == 0 {
		return nil, fmt.Errorf("invalid bounded file")
	}
	return b, nil
}
func decode(b []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if d.Decode(v) != nil || d.Decode(new(any)) != io.EOF {
		return fmt.Errorf("invalid operator input")
	}
	return nil
}
func run() int {
	enabled := flag.Bool("enable", false, "requires a separate explicit human approval; default disabled")
	config := flag.String("config", "", "private dedicated diagnostic config")
	approval := flag.String("approval", "", "private approval envelope")
	evidence := flag.String("approval-evidence", "", "private exact human decision text whose SHA256 is pinned")
	flag.Parse()
	if !*enabled {
		fmt.Fprintln(os.Stderr, "DIAGNOSTIC_DISABLED")
		return 2
	}
	var c struct {
		Batch    rt.LFPBatchConfig    `json:"batch"`
		Provider rt.LFPProviderConfig `json:"provider"`
	}
	var a rt.LFPDiagnosticApproval
	b, e := privateRead(*config)
	if e != nil || decode(b, &c) != nil || c.Batch.Participant != "executor" {
		return 2
	}
	b, e = privateRead(*approval)
	if e != nil || decode(b, &a) != nil {
		return 2
	}
	b, e = privateRead(*evidence)
	if e != nil {
		return 2
	}
	digest := sha256.Sum256(b)
	if hex.EncodeToString(digest[:]) != a.EvidenceSHA256 {
		return 2
	}
	l, e := rt.OpenLFPBatch(c.Batch.Directory, c.Batch.ID)
	if e != nil {
		return 2
	}
	result, e := rt.RunLFPDiagnostic(context.Background(), l, true, a, c.Provider)
	if result.RoundID != "" {
		if json.NewEncoder(os.Stdout).Encode(result) != nil {
			return 2
		}
	}
	if e != nil {
		return 2
	}
	if result.Outcome != "success" {
		return 1
	}
	return 0
}
func main() { os.Exit(run()) }
