package api_test

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/ArtikGenius/zatvor/internal/api"
)

// codeConst matches the error-code constants of the error packages:
// CodeXxx = "..." and WarnXxx = "...".
var codeConst = regexp.MustCompile(`\b(?:Code|Warn)[A-Za-z]*\s*=\s*"([a-z0-9_]+)"`)

// TestCodesComplete walks every non-test Go file under internal/ for error
// code constants and requires each in api.Codes(), so a new code cannot ship
// without a UI text (TestUICatalogHasEveryCode).
func TestCodesComplete(t *testing.T) {
	have := map[string]bool{}
	for _, c := range api.Codes() {
		have[c] = true
	}
	found := 0
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, m := range codeConst.FindAllSubmatch(src, -1) {
			found++
			if code := string(m[1]); !have[code] {
				t.Errorf("%s: code %q is not in api.Codes()", path, code)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if found < 40 {
		t.Fatalf("found only %d code constants; the walk is broken", found)
	}
	for _, c := range []string{"daemon_unreachable", "daemon_not_running", "busy"} {
		if !have[c] {
			t.Errorf("api.Codes() lacks %q", c)
		}
	}
}

func TestCodesSortedAndUnique(t *testing.T) {
	cs := api.Codes()
	if !slices.IsSorted(cs) {
		t.Error("api.Codes() is not sorted")
	}
	if len(slices.Compact(slices.Clone(cs))) != len(cs) {
		t.Error("api.Codes() has duplicates")
	}
}

// TestUICatalogHasEveryCode: both languages have a text and a hint for
// every code (brief §6 Errors).
func TestUICatalogHasEveryCode(t *testing.T) {
	for _, lang := range []string{"ru", "en"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "ui", "src", "i18n", lang+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var cat map[string]string
		if err := json.Unmarshal(raw, &cat); err != nil {
			t.Fatalf("%s.json: %v", lang, err)
		}
		for _, code := range api.Codes() {
			for _, key := range []string{"error." + code, "error." + code + ".hint"} {
				if strings.TrimSpace(cat[key]) == "" {
					t.Errorf("%s.json: %q is missing or empty", lang, key)
				}
			}
		}
	}
}
