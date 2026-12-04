//go:build integration

package control

import (
	"net/http"
	"strings"
	"testing"
)

// A caller who sees the service account but may not take every delete is refused before any list is answered, expect given or not, dry run or not, and the body names none of the rows it may not see: the service account's delete refused, or its key hidden.
func TestPseudoAgentRemoval_RefusedBeforeAnyList(t *testing.T) {
	for _, tc := range []struct {
		name   string
		setup  func(w *agentRemovalWorld)
		status int
	}{
		{"the service account's delete refused, its key hidden", func(w *agentRemovalWorld) {
			*w.denied = "service-accounts.delete"
			w.hidden[w.agent.Key.ID] = true
		}, http.StatusForbidden},
		{"its key hidden", func(w *agentRemovalWorld) { w.hidden[w.agent.Key.ID] = true }, http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newAgentRemovalWorld(t)
			tc.setup(w)
			defer func() { *w.denied = "" }()
			secrets := []string{w.agent.Key.ID, w.agent.Key.Name}
			for _, spec := range []map[string]any{{}, {"expect": []string{}}} {
				for _, dry := range []bool{true, false} {
					rec, _ := w.remove(t, "bob", spec, dry)
					body := rec.Body.String()
					if r := refusalOf(t, rec); rec.Code != tc.status || r.Pointer != "/spec/serviceAccountId" {
						t.Errorf("expect %v, dry run %v: %d %s, want %d at /spec/serviceAccountId", spec["expect"], dry, rec.Code, body, tc.status)
					}
					for _, s := range secrets {
						if strings.Contains(body, s) {
							t.Errorf("expect %v, dry run %v: the answer names %q: %s", spec["expect"], dry, s, body)
						}
					}
				}
			}
			if left := w.stillStored(t, w.agentRows(t)); len(left) != 5 {
				t.Errorf("rows left %v, want all five", left)
			}
		})
	}
}
