package protect

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// TestViewJSONHasNoNullLists: the UI reads every list of the view as an
// array; a nil slice sent as null broke the panel at stage 2 acceptance.
func TestViewJSONHasNoNullLists(t *testing.T) {
	for name, v := range map[string]any{
		"zero view":    View{},
		"empty group":  View{Groups: []GroupView{{ID: "ai"}}},
		"view pointer": &View{},
	} {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		var doc any
		if err := json.Unmarshal(b, &doc); err != nil {
			t.Fatal(err)
		}
		var nulls []string
		var walk func(string, any)
		walk = func(p string, x any) {
			switch x := x.(type) {
			case nil:
				nulls = append(nulls, p)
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
		if len(nulls) > 0 {
			t.Errorf("%s: null at %v", name, nulls)
		}
	}
}

// TestViewJSONBlockFields: the stage 3a fields reach the UI under their
// JSON names (Task 8 reads them).
func TestViewJSONBlockFields(t *testing.T) {
	v := View{Groups: []GroupView{{ID: "ai", Isolation: "cut+frozen", Level: "cut", CutError: "helper_timeout",
		Apps: []AppView{{ID: "claude", Status: StatusNotBlockableArgs}}}}}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"isolation":"cut+frozen"`, `"level":"cut"`, `"cutError":"helper_timeout"`, `"status":"not_blockable_args"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("%s missing in %s", want, b)
		}
	}
	b, _ = json.Marshal(GroupView{ID: "x"})
	for _, absent := range []string{"isolation", "cutError"} {
		if strings.Contains(string(b), absent) {
			t.Errorf("%s set on a group without blocks: %s", absent, b)
		}
	}
}

// D6: a polite close in progress and what it left reach the UI.
func TestViewJSONPoliteClose(t *testing.T) {
	b, err := json.Marshal(GroupView{ID: "ai", Closing: true, Apps: []AppView{{ID: "claude", Status: StatusClosePending}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"closing":true`, `"status":"close_pending"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("%s missing in %s", want, b)
		}
	}
	if b, _ := json.Marshal(GroupView{ID: "x"}); strings.Contains(string(b), "closing") {
		t.Errorf("closing set on a group that is not closing: %s", b)
	}
}
