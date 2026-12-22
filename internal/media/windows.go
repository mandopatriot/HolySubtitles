package media

// Where the plugin listens: Windows windows of WindowMs, spread evenly over
// the runtime less the end credits. The credits are mostly music; a window
// there hears nothing to match, and one such window hung Whisper Pro ASR's
// language detection.
const (
	Windows      = 12
	WindowMs     = 90_000
	CreditsMinMs = 180_000 // the end left out: at least this,
	CreditsShare = 0.08    // or this share of the runtime, whichever is more
	// ShortMs is where CreditsMinMs is a sixth of the runtime. A shorter
	// video leaves out a sixth: of a 12 minute cartoon, which talks to the
	// end, all of CreditsMinMs left up to 37% of the lines unheard.
	ShortMs = 6 * CreditsMinMs
	// windowStepMs is how far apart the windows of a short video start, at
	// least: each has a third of its sound to itself, or more.
	windowStepMs = WindowMs / 3
)

// WindowStarts gives the start of each window for a video of durationMs.
// Window i starts at (2i+1)/(2n) of the runtime less the credits and less
// one window, so every window ends before the credits. A video shorter than
// ShortMs has as many as start windowStepMs apart, at most Windows, from its
// start to its last sixth: one up to 2:24, five from 4:12.
func WindowStarts(durationMs int64) []int64 {
	if durationMs <= 0 {
		return nil
	}
	if durationMs < ShortMs {
		room := max(durationMs-durationMs/6-WindowMs, 0)
		out := make([]int64, min(Windows, 1+room/windowStepMs))
		for i := 1; i < len(out); i++ {
			out[i] = room * int64(i) / int64(len(out)-1)
		}
		return out
	}
	span := durationMs - max(CreditsMinMs, int64(float64(durationMs)*CreditsShare))
	out := make([]int64, Windows)
	for i := range int64(Windows) {
		out[i] = (span - WindowMs) * (2*i + 1) / (2 * Windows)
	}
	return out
}
