package protect

import (
	"encoding/json"
	"fmt"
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
