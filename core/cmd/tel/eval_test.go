package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCompareEvalOutputModes(t *testing.T) {
	tests := []struct {
		mode     string
		output   string
		expected string
		want     bool
	}{
		{mode: "exact", output: "hello", expected: "hello", want: true},
		{mode: "contains", output: "hello world", expected: "world", want: true},
		{mode: "json", output: `{"a":1,"b":[true]}`, expected: `{"b":[true],"a":1}`, want: true},
		{mode: "json", output: `{"a":1}`, expected: `{"a":2}`, want: false},
	}
	for _, test := range tests {
		passed, err := compareEvalOutput(test.mode, test.output, test.expected)
		if err != nil || passed != test.want {
			t.Errorf("mode=%s passed=%t err=%v; want %t", test.mode, passed, err, test.want)
		}
	}
	if _, err := compareEvalOutput("json", "not JSON", `{}`); err == nil {
		t.Fatal("expected invalid actual JSON error")
	}
}

func TestEvalRejectsInvalidDatasetBeforeProviderSetup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "eval.json")
	if err := os.WriteFile(path, []byte(`{"model":"test","provider":{"type":"unknown"},"cases":[{"input":"x","expected":"y","match":"regex"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runEval([]string{path}); err == nil {
		t.Fatal("expected unsupported match mode error")
	}
}
