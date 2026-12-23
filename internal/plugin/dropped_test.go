package plugin

import "testing"

// A full queue drops the oldest job that waits, never one being checked: a
// stop would lose it, and it would be counted as dropped though it is done.
func TestQueueFullKeepsRunning(t *testing.T) {
	a, _ := testApp(t, readySettings(), t.TempDir())
	for i := range int64(maxPending) {
		a.st.push(Job{TitleID: i + 1, FileID: 1, Path: "x.srt"})
	}
	running, ok, _ := a.next()
	if !ok || running.TitleID != 1 {
		t.Fatalf("took %+v", running)
	}
	if d := a.st.push(Job{TitleID: 900}); d == nil || d.TitleID != 2 {
		t.Errorf("dropped %+v, want title 2's", d)
	}
	if p := pendingOf(a); len(p) != maxPending || p[0] != running || p[1].TitleID != 3 || p[maxPending-1].TitleID != 900 {
		t.Errorf("%d waiting, first %+v", len(p), p[0])
	}
}
