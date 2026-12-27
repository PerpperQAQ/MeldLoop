package runtime

import (
	"strings"
	"testing"
)

func TestSettledContainerInventory(t *testing.T) {
	old, other := strings.Repeat("a", 64), strings.Repeat("b", 64)
	ids, names := map[string]bool{old: true}, map[string]bool{"owned": true}
	for _, input := range []string{old + "|unrelated|", other + "|owned|", other + "|different|admission", "bad|different|", "unexpected stdout"} {
		if absentFromInventory(input, "admission", ids, names) {
			t.Errorf("accepted unresolved inventory %q", input)
		}
	}
	for _, input := range []string{"", other + "|different|another"} {
		if !absentFromInventory(input, "admission", ids, names) {
			t.Errorf("rejected unrelated inventory %q", input)
		}
	}
}
