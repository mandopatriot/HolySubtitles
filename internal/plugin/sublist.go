package plugin

import "os"

// checkRules goes up when a release changes what a check decides, and also when
// it can check what the one before couldn't: another container, such as MP4, or
// a language BaseLanguage didn't know. Each report has the number it was made
// with. 0 is a check from before 2.4.
const checkRules = 1

// fileStamp tells a changed file without reading it. Zero is not known.
type fileStamp struct {
	Size  int64 `json:"size,omitempty"`
	ModMs int64 `json:"mod_ms,omitempty"` // Unix ms
}

func stampOf(p string) (fileStamp, bool) {
	fi, err := os.Stat(p)
	if err != nil {
		return fileStamp{}, false
	}
	return fileStamp{fi.Size(), fi.ModTime().UnixMilli()}, true
}
