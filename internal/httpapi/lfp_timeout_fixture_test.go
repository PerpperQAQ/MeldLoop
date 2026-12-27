package httpapi

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Only the short timeout fixture uses shell builtins. The normal stop/revoke
// cases retain Node parent, child and detached writers. The production timer
// still starts before command spawn and remains exactly 1800 ms.
func lfpTimeoutHeartbeat() string {
	writer := `name=$1
IFS= read -r stat < /proc/$$/stat
printf '%s\n' "$stat" > "$name.meta"
while :; do read -r up rest < /proc/uptime; printf '%s\n' "$up" >> "$name"; sleep 0.05; done`
	return "sh -c " + shellLFPQuote(writer) + " writer child &\nsetsid sh -c " + shellLFPQuote(writer) + " writer detached &\n" + strings.Replace(writer, "name=$1", "name=parent", 1)
}

func lfpTimeoutWritersReady(t *testing.T, f *lfpToolFixture) map[string]any {
	t.Helper()
	before := map[string]int{}
	stats := map[string][]string{}
	evidence := map[string]any{}
	for _, name := range []string{"parent", "child", "detached"} {
		raw, e := os.ReadFile(filepath.Join(f.ws, name+".meta"))
		if e != nil {
			t.Fatal(e)
		}
		fields := strings.Fields(string(raw))
		if len(fields) < 6 {
			t.Fatal("invalid proc stat", name)
		}
		stats[name] = fields
		data, e := os.ReadFile(filepath.Join(f.ws, name))
		if e != nil {
			t.Fatal(e)
		}
		before[name] = len(data)
		lines := strings.Fields(string(data))
		if len(lines) == 0 {
			t.Fatal("no heartbeat", name)
		}
		first, e := strconv.ParseFloat(lines[0], 64)
		if e != nil {
			t.Fatal(e)
		}
		evidence[name] = map[string]any{"pid": fields[0], "ppid": fields[3], "pgid": fields[4], "sid": fields[5], "first_uptime_seconds": first}
	}
	if stats["child"][3] != stats["parent"][0] || stats["child"][5] != stats["parent"][5] || stats["detached"][0] != stats["detached"][5] || stats["detached"][5] == stats["parent"][5] {
		t.Fatal("writer relationships not established", stats)
	}
	time.Sleep(120 * time.Millisecond)
	for name, n := range before {
		data, e := os.ReadFile(filepath.Join(f.ws, name))
		if e != nil || len(data) <= n {
			t.Fatal("writer not advancing before timeout", name, e)
		}
	}
	return evidence
}
