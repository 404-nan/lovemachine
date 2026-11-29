package gitsafety

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

type scopeGoldenCase struct {
	Name string    `json:"name"`
	A    PathScope `json:"a"`
	B    PathScope `json:"b"`
	Want bool      `json:"want"`
}

func TestScopeConflictGoldenCases(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "scope-conflicts.golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []scopeGoldenCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) < 5 {
		t.Fatalf("too few golden cases: %d", len(cases))
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			if got := scopesConflict(tc.A, tc.B); got != tc.Want {
				t.Fatalf("scopesConflict(%+v,%+v)=%v, want %v", tc.A, tc.B, got, tc.Want)
			}
		})
	}
}
