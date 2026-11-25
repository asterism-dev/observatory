package policy

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Every action the code checks must be listed, or built-in grants and /api/me permissions would skip it.
func TestActionsListEveryCheckedAction(t *testing.T) {
	found := 0
	action := regexp.MustCompile(`"((?:compute|secrets|integrations|images|telemetry|iam):[a-z]+:[a-z]+)"`)
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, m := range action.FindAllStringSubmatch(string(src), -1) {
			found++
			if !slices.Contains(Actions, m[1]) {
				t.Errorf("%s: %s is not in Actions", path, m[1])
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if found < 50 {
		t.Fatalf("only %d action literals found; is the scan looking at the code?", found)
	}
}
