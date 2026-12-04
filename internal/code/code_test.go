package code

import (
	"strings"
	"testing"
)

// LAB-91-P4: codes are letters (no I, l, O) then four digits, at least six letters.
func TestCode(t *testing.T) {
	seen := map[string]bool{}
	counts := map[byte]int{}
	for i := 0; i < 20000; i++ {
		c := New(6)
		if !Pattern.MatchString(c) || len(c) != 10 {
			t.Fatalf("bad code %q", c)
		}
		if strings.ContainsAny(c, "IlO") {
			t.Fatalf("look-alike letter in %q", c)
		}
		if seen[c] {
			t.Fatalf("duplicate %q", c)
		}
		seen[c] = true
		for j := 0; j < 6; j++ {
			counts[c[j]]++
		}
	}
	if len(counts) != len(Letters) {
		t.Fatalf("only %d letters used", len(counts))
	}
	// 120000 letters over 48: about 2500 each; a biased pick would skew far more than this.
	for ch, n := range counts {
		if n < 2000 || n > 3000 {
			t.Errorf("letter %q drawn %d times", ch, n)
		}
	}
	if c := New(3); len(c) != 10 {
		t.Errorf("New(3) gave %q; below the minimum is raised to 6", c)
	}
	if c := New(9); len(c) != 13 || !Pattern.MatchString(c) {
		t.Errorf("New(9) gave %q", c)
	}
}
