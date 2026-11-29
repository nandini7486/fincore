package audit

import "testing"

func TestCleanMakesValuesStorable(t *testing.T) {
	for in, want := range map[string]string{
		"plain":         "plain",
		"a\x00b":        "a�b",
		"bad \xff utf8": "bad � utf8",
		"":              "",
		"ok ₹ é":        "ok ₹ é",
	} {
		if got := clean(in); got != want {
			t.Errorf("clean(%q) = %q, want %q", in, got, want)
		}
	}
	got := cleanValue(map[string]any{"k\x00": []any{"v\x00", 1, map[string]any{"n": "x\xff"}}, "s": []string{"\x00"}}).(map[string]any)
	inner := got["k�"].([]any)
	if inner[0] != "v�" || inner[1] != 1 || inner[2].(map[string]any)["n"] != "x�" || got["s"].([]string)[0] != "�" {
		t.Fatalf("nested values not cleaned: %#v", got)
	}
}
