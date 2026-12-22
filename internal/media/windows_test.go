package media

import "testing"

func TestWindowStarts(t *testing.T) {
	for _, c := range []struct {
		name       string
		durationMs int64
		creditsMs  int64 // the end no window may reach into
		windows    int
	}{
		// Secret Invasion S01E04: 35:46; its old last window began at 32:47,
		// in the credits, and hung Whisper.
		{"episode", 2_146_000, CreditsMinMs, Windows},
		{"2 h 38 min film", 9_480_000, int64(9_480_000 * CreditsShare), Windows},
		// A short video leaves out a sixth, and has a window for each 30 s.
		{"18 min", ShortMs, CreditsMinMs, Windows},
		{"17:59", ShortMs - 1000, (ShortMs - 1000) / 6, Windows},
		{"10 min short", 600_000, 100_000, Windows},
		{"7:30", 450_000, 75_000, 10},
		{"4:30", 270_000, 45_000, 5},
		{"4:12", 252_000, 42_000, 5},
		{"4:11", 251_000, 251_000 / 6, 4},
		{"200 s", 200_000, 200_000 / 6, 3},
	} {
		s := WindowStarts(c.durationMs)
		if len(s) != c.windows {
			t.Fatalf("%s: %d windows, want %d", c.name, len(s), c.windows)
		}
		for i, st := range s {
			if st < 0 || (i > 0 && st < s[i-1]+windowStepMs) {
				t.Errorf("%s: window %d starts at %d after %v", c.name, i, st, s[:i])
			}
		}
		end := s[len(s)-1] + WindowMs
		if end > c.durationMs-c.creditsMs {
			t.Errorf("%s: last window ends at %d, inside the last %d ms", c.name, end, c.creditsMs)
		}
		if 5*end < 4*c.durationMs {
			t.Errorf("%s: heard to %d only, under four fifths of it", c.name, end)
		}
	}
	if s := WindowStarts(2_146_000); s[Windows-1] >= 1_966_805 {
		t.Errorf("S01E04's last window starts at %d, at or after the old credits window (1966805)", s[Windows-1])
	}
	// Too short for two windows 30 s apart: one, from the start.
	for _, dur := range []int64{60_000, 90_000, 91_000, 143_000} {
		if s := WindowStarts(dur); len(s) != 1 || s[0] != 0 {
			t.Errorf("%d ms video: %v, want one window from 0", dur, s)
		}
	}
	if s := WindowStarts(0); s != nil {
		t.Errorf("no duration: %v", s)
	}
}
