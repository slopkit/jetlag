package clock

import (
	"testing"
	"time"
)

func TestParseOffset(t *testing.T) {
	day := 24 * time.Hour
	tests := []struct {
		in      string
		want    time.Duration
		wantErr bool
	}{
		{"30d", 30 * day, false},
		{"+30d", 30 * day, false},
		{"-2h", -2 * time.Hour, false},
		{"1d12h", 36 * time.Hour, false},
		{"1w", 7 * day, false},
		{"90m30s", 90*time.Minute + 30*time.Second, false},
		{"1.5h", 90 * time.Minute, false},
		{"250ms", 250 * time.Millisecond, false},
		{"0", 0, false},
		{" 5m ", 5 * time.Minute, false},
		{"", 0, true},
		{"30", 0, true},
		{"d", 0, true},
		{"-", 0, true},
		{"5x", 0, true},
		{"1h-5m", 0, true},
		{"99999999999d", 0, true},
	}
	for _, tt := range tests {
		got, err := ParseOffset(tt.in)
		if (err != nil) != tt.wantErr {
			t.Errorf("ParseOffset(%q) error = %v, wantErr %v", tt.in, err, tt.wantErr)
			continue
		}
		if err == nil && got != tt.want {
			t.Errorf("ParseOffset(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
}

func TestFormatOffset(t *testing.T) {
	tests := map[time.Duration]string{
		30 * 24 * time.Hour:             "+30d",
		-2 * time.Hour:                  "-2h",
		36 * time.Hour:                  "+1d12h",
		90*time.Minute + 30*time.Second: "+1h30m30s",
		0:                               "0s",
		200 * time.Millisecond:          "0s",
		-(24*time.Hour + 5*time.Second): "-1d5s",
	}
	for in, want := range tests {
		if got := FormatOffset(in); got != want {
			t.Errorf("FormatOffset(%v) = %q, want %q", in, got, want)
		}
	}
}
