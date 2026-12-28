package core

import (
	"testing"
	"time"
)

func TestInWords(t *testing.T) {
	for d, want := range map[time.Duration]string{
		3 * time.Minute:              "3 minutes",
		time.Hour:                    "1 hour",
		90 * time.Minute:             "1 hour 30 minutes",
		24 * time.Hour:               "1 day",
		61500 * time.Millisecond:     "1 minute 1 second",
		10 * time.Second:             "10 seconds",
		40 * time.Millisecond:        "40ms",
		50*time.Hour + 2*time.Second: "2 days 2 hours 2 seconds",
	} {
		if got := InWords(d); got != want {
			t.Errorf("InWords(%s) = %q, want %q", d, got, want)
		}
	}
}
