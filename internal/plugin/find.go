package plugin

import (
	"path"
	"slices"
	"strings"
)

// sharing are the title's other videos that have r's file beside them too, as
// Film.mkv and Film.mp4 both have Film.en.srt. It may fit those, and a turn-down
// or a sync changes it for all. HolyArrs has no row of it for a video whose
// subtitles it never looked at, so the videos' names count too.
//
// HolyArrs gives paths inside a Library folder and doesn't say which one. A
// Version has one, but two Versions may have the same. So a video of another
// Version that isn't in folder, where r's file is, has files of its own: an HD
// and a 4K copy can have the same names. While folder is away it counts.
func sharing(folders []Folder, folder string, files []FileView, r SubRow) (out []FileView) {
	own := slices.IndexFunc(files, func(f FileView) bool { return f.FileID == r.FileID })
	if own < 0 {
		return nil
	}
	name := func(f FileView) string { return strings.TrimSuffix(f.RelativePath, path.Ext(f.RelativePath)) }
	for _, f := range files {
		if f.FileID == r.FileID || !strings.EqualFold(name(f), name(files[own])) && !slices.ContainsFunc(f.Subtitles, func(o SubRow) bool {
			return o.Place == "beside" && o.State == "present" && eqStr(o.RelativePath, r.RelativePath)
		}) {
			continue
		}
		if f.VersionID == files[own].VersionID || mayHold(folders, folder, f.RelativePath) {
			out = append(out, f)
		}
	}
	return out
}
