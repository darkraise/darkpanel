package core

import (
	"fmt"
	"strings"
	"time"
)

// InWords is d as a sentence writes it, such as "3 minutes" or "1 hour 30 minutes",
// where a Duration's own text is 3m0s. It leaves out what is less than a second,
// unless d is.
func InWords(d time.Duration) string {
	if d < time.Second {
		return d.String()
	}
	var parts []string
	for _, unit := range []struct {
		size time.Duration
		name string
	}{{24 * time.Hour, "day"}, {time.Hour, "hour"}, {time.Minute, "minute"}, {time.Second, "second"}} {
		n := d / unit.size
		if d -= n * unit.size; n == 1 {
			parts = append(parts, "1 "+unit.name)
		} else if n > 1 {
			parts = append(parts, fmt.Sprintf("%d %ss", n, unit.name))
		}
	}
	return strings.Join(parts, " ")
}
