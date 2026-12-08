package settings

import (
	"encoding/json"
	"fmt"
	"testing"
)

// nullPaths lists every JSON null in v, by path. The UI reads these lists as
// arrays; a Go nil slice would reach it as null and break the panel (stage 2
// acceptance: Программы, Разрешённые адреса and Сети rendered nothing).
func nullPaths(t *testing.T, v any) []string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var doc any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	var out []string
	var walk func(string, any)
	walk = func(p string, x any) {
		switch x := x.(type) {
		case nil:
			out = append(out, p)
		case map[string]any:
			for k, v := range x {
				walk(p+"."+k, v)
			}
		case []any:
			for i, v := range x {
				walk(fmt.Sprintf("%s[%d]", p, i), v)
			}
		}
	}
	walk("$", doc)
	return out
}

func TestProtectionJSONHasNoNullLists(t *testing.T) {
	for name, v := range map[string]any{
		"defaults":         Defaults(),
		"defaults pointer": func() *Settings { s := Defaults(); return &s }(),
		"empty group":      Protection{Groups: []Group{{ID: "g"}}},
		"zero protection":  Protection{},
	} {
		if n := nullPaths(t, v); len(n) > 0 {
			t.Errorf("%s: null at %v", name, n)
		}
	}
}

func TestProtectionJSONRoundTripKeepsValues(t *testing.T) {
	p := Protection{Enabled: true, Groups: []Group{{ID: "ai", Apps: []AppRef{{Catalog: "claude"}}, Rule: Rule{Countries: []string{"NL"}}}},
		Trusted: []TrustedNet{{MAC: "aa", Name: "home"}}, Failover: Failover{Profiles: []string{"p1"}}}
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var q Protection
	if err := json.Unmarshal(b, &q); err != nil {
		t.Fatal(err)
	}
	if q.Groups[0].Apps[0].Catalog != "claude" || q.Groups[0].Rule.Countries[0] != "NL" || q.Trusted[0].MAC != "aa" || q.Failover.Profiles[0] != "p1" || !q.Enabled {
		t.Fatalf("round trip lost values: %+v", q)
	}
}
