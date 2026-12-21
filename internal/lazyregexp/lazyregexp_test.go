package lazyregexp

import (
	"reflect"
	"regexp"
	"sync"
	"testing"
)

func TestSameAnswersAsRegexp(t *testing.T) {
	for _, pattern := range []string{`^([a-z]+)=([0-9]{1,3})$`, `[a-z]([0-9])`} {
		lazy, re := New(pattern), regexp.MustCompile(pattern)
		if lazy.String() != re.String() {
			t.Errorf("String() is %q, want %q", lazy.String(), re.String())
		}
		for _, s := range []string{"", "ab=12", "ab=1234", "a1 b2"} {
			for name, got := range map[string][2]any{
				"MatchString":           {lazy.MatchString(s), re.MatchString(s)},
				"FindString":            {lazy.FindString(s), re.FindString(s)},
				"FindStringSubmatch":    {lazy.FindStringSubmatch(s), re.FindStringSubmatch(s)},
				"FindAllStringSubmatch": {lazy.FindAllStringSubmatch(s, -1), re.FindAllStringSubmatch(s, -1)},
				"FindAllSubmatch":       {lazy.FindAllSubmatch([]byte(s), -1), re.FindAllSubmatch([]byte(s), -1)},
				"ReplaceAllString":      {lazy.ReplaceAllString(s, "<$1>"), re.ReplaceAllString(s, "<$1>")},
			} {
				if !reflect.DeepEqual(got[0], got[1]) {
					t.Errorf("%s of %q on %q: %v, want %v", name, pattern, s, got[0], got[1])
				}
			}
		}
	}
}

func TestCompiledOnceOnFirstUse(t *testing.T) {
	re := &Regexp{str: `^a+$`}
	if re.re != nil {
		t.Fatal("compiled before its first use")
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if !re.MatchString("aa") {
				t.Error("aa does not match")
			}
		})
	}
	wg.Wait()
	first := re.re
	if re.MatchString("b") || re.re != first {
		t.Error("compiled again, or b matches")
	}
}

// TestBadPatternFailsEveryTestBinary: a program compiles a pattern when it
// needs it, a test binary at once, so a bad one cannot reach a release.
func TestBadPatternFailsEveryTestBinary(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("New of a pattern that does not compile returned in a test binary")
		}
	}()
	New(`(`)
}
