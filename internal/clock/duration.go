package clock

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

var units = map[string]time.Duration{
	"ns": time.Nanosecond,
	"us": time.Microsecond,
	"µs": time.Microsecond,
	"ms": time.Millisecond,
	"s":  time.Second,
	"m":  time.Minute,
	"h":  time.Hour,
	"d":  24 * time.Hour,
	"w":  7 * 24 * time.Hour,
}

// ParseOffset parses an Offset such as "30d", "-2h", "1d12h" or "90m30s".
//
// It accepts everything time.ParseDuration does, plus "d" (24 hours) and "w"
// (7 days). A day here is always 24 hours: Wall Clock arithmetic in a Clock
// Shift is on elapsed time, so there are no calendar days and no time zones.
func ParseOffset(s string) (time.Duration, error) {
	orig := s
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("offset: empty value")
	}
	neg := false
	switch s[0] {
	case '-':
		neg = true
		s = s[1:]
	case '+':
		s = s[1:]
	}
	if s == "0" {
		return 0, nil
	}
	if s == "" {
		return 0, fmt.Errorf("offset: invalid value %q", orig)
	}
	var total float64
	for s != "" {
		i := 0
		for i < len(s) && (s[i] == '.' || (s[i] >= '0' && s[i] <= '9')) {
			i++
		}
		if i == 0 {
			return 0, fmt.Errorf("offset: invalid value %q (expected a number)", orig)
		}
		num, err := strconv.ParseFloat(s[:i], 64)
		if err != nil {
			return 0, fmt.Errorf("offset: invalid value %q: %v", orig, err)
		}
		s = s[i:]
		j := 0
		for j < len(s) && !(s[j] == '.' || (s[j] >= '0' && s[j] <= '9')) {
			j++
		}
		if j == 0 {
			return 0, fmt.Errorf("offset: invalid value %q (missing unit, use s, m, h, d or w)", orig)
		}
		unit, ok := units[s[:j]]
		if !ok {
			return 0, fmt.Errorf("offset: invalid value %q (unknown unit %q, use s, m, h, d or w)", orig, s[:j])
		}
		s = s[j:]
		total += num * float64(unit)
		if total > math.MaxInt64/2 {
			return 0, fmt.Errorf("offset: %q is out of range", orig)
		}
	}
	d := time.Duration(math.Round(total))
	if neg {
		d = -d
	}
	return d, nil
}

// FormatOffset renders d with a leading sign and whole days, for example
// "+30d", "-2h30m" or "+1d12h". Sub-second precision is dropped. It is the
// inverse of ParseOffset for whole-second values.
func FormatOffset(d time.Duration) string {
	sign := "+"
	if d < 0 {
		sign = "-"
		d = -d
	}
	secs := int64(d.Round(time.Second) / time.Second)
	if secs == 0 {
		return "0s"
	}
	var b strings.Builder
	b.WriteString(sign)
	for _, u := range []struct {
		name string
		secs int64
	}{{"d", 86400}, {"h", 3600}, {"m", 60}, {"s", 1}} {
		if n := secs / u.secs; n > 0 {
			fmt.Fprintf(&b, "%d%s", n, u.name)
			secs %= u.secs
		}
	}
	return b.String()
}
