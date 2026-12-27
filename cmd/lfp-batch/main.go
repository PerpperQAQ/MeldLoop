// lfp-batch is an operator-only local utility. It never invokes a model and
// cannot reset, refund or silently repair an existing batch ledger.
package main

import (
	rt "agentflow/internal/runtime"
	"encoding/json"
	"flag"
	"fmt"
	"os"
)

func main() {
	action := flag.String("action", "status", "init, status, provider-check, or seed-hash")
	directory := flag.String("directory", "", "absolute ledger or seed directory")
	id := flag.String("id", "", "batch ID")
	file := flag.String("file", "", "explicit spec or provider configuration file")
	flag.Parse()
	var value any
	var e error
	switch *action {
	case "init":
		var spec rt.LFPBatchSpec
		e = read(*file, &spec)
		if e == nil {
			e = rt.InitializeLFPBatch(*directory, spec)
		}
		value = map[string]any{"initialized": e == nil, "id": spec.ID}
	case "status":
		var ledger *rt.LFPBatchLedger
		ledger, e = rt.OpenLFPBatch(*directory, *id)
		if e == nil {
			value, e = ledger.Snapshot()
		}
	case "provider-check":
		var p rt.LFPProviderConfig
		e = read(*file, &p)
		if e == nil {
			value, e = rt.InspectLFPProvider(p)
		}
	case "seed-hash":
		value, e = rt.LFPWorkspaceDigest(*directory)
	default:
		e = fmt.Errorf("unsupported action")
	}
	if e != nil {
		fmt.Fprintln(os.Stderr, "operation refused:", e)
		os.Exit(1)
	}
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	if e = encoder.Encode(value); e != nil {
		os.Exit(1)
	}
}
func read(path string, v any) error {
	info, e := os.Lstat(path)
	if e != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return fmt.Errorf("private regular configuration required")
	}
	raw, e := os.ReadFile(path)
	if e != nil {
		return fmt.Errorf("configuration unavailable")
	}
	if json.Unmarshal(raw, v) != nil {
		return fmt.Errorf("configuration invalid")
	}
	return nil
}
