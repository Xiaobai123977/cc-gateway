package textutil

import "testing"

func TestClip(t *testing.T) {
	const input = "界abc"
	for limit, want := range []string{"", ".", "..", "...", "...", "...", input} {
		if got := Clip(input, limit); got != want {
			t.Errorf("Clip(%q, %d) = %q, want %q", input, limit, got, want)
		}
	}
	if got := Clip("界abcd", 6); got != "界..." {
		t.Errorf("Clip at a full rune boundary = %q", got)
	}
}
