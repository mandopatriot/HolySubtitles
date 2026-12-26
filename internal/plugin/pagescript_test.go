package plugin

import (
	"os/exec"
	"strings"
	"testing"
)

// A name or a subtitle's line without spaces wraps on a phone, wherever the
// pages put one: a report's head and spots, the title's name, an answer.
func TestLongWordsWrap(t *testing.T) {
	for _, sel := range []string{"h2", ".card p", ".report-head", "ul.spots li", ".name", ".note", ".now", ".badge"} {
		found := false
		for _, rule := range strings.Split(string(statusStyle), "}") {
			sels, body, _ := strings.Cut(rule, "{")
			if i := strings.LastIndex(sels, "*/"); i >= 0 {
				sels = sels[i+2:]
			}
			for _, s := range strings.Split(sels, ",") {
				found = found || strings.TrimSpace(s) == sel && strings.Contains(body, "overflow-wrap: anywhere")
			}
		}
		if !found {
			t.Errorf("%s doesn't break a long word", sel)
		}
	}
}

// The pages' own scripts, run on a small stand-in for a browser
// (testdata/page_test.js). Skipped where there is no Node.
func TestPagesInNode(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node to run the pages' scripts with")
	}
	if out, err := exec.Command(node, "testdata/page_test.js").CombinedOutput(); err != nil {
		t.Errorf("%v\n%s", err, out)
	}
}
