package plugin

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// Folder is one Library folder the owner approved, as the plugin sees it.
type Folder struct {
	Name string
	Path string
}

// parseFolders reads HOLYARRS_PLUGIN_FOLDERS, a JSON map of name to path,
// sorted by name so lookups are always tried in the same order.
func parseFolders(raw string) ([]Folder, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return nil, fmt.Errorf("HOLYARRS_PLUGIN_FOLDERS: %w", err)
	}
	var out []Folder
	for n, p := range m {
		if p != "" {
			out = append(out, Folder{Name: n, Path: p})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// ErrNotFound means no approved folder holds both files.
var ErrNotFound = errors.New("not found in any approved folder")

// errFolderAway means a file wasn't found while an approved folder can't be
// read, so it may be there again later. Unlike ErrNotFound it is tried again.
var errFolderAway = errors.New("a Library folder is away")

// errMoving means the video and its subtitle are in two approved folders.
// HolyArrs moves a title's videos first and the rest once they are all there,
// hours later for a long show between disks. It is tried again too.
var errMoving = errors.New("the video and its subtitle are in different Library folders")

// ErrTwoCopies means different files share one path in two Library folders.
var ErrTwoCopies = errors.New("two copies at the same path")

// Located is a candidate's two files on disk.
type Located struct {
	Folder string
	Video  string
	Sub    string
	// video is the state the video was in when the check opened it (videoState).
	video string
}

// locate finds the folder that holds both the video and the subtitle, given
// their paths inside a Library folder. A path that leaves the folder, by ".."
// or by a link pointing outside it, is refused. HolyArrs doesn't say which
// folder a file is in, so two folders holding different files at the same
// paths (an HD and a 4K copy) are refused too: the other copy's timing must
// never decide what happens to this one.
func locate(folders []Folder, videoRel, subRel string) (Located, error) {
	for _, rel := range []string{videoRel, subRel} {
		if !safeRel(rel) {
			return Located{}, fmt.Errorf("refused path %q: it is not inside a Library folder", rel)
		}
	}
	if len(folders) == 0 {
		return Located{}, fmt.Errorf("%w: no Library folder is approved yet; approve the folders that hold your movies and shows", ErrNotFound)
	}
	var found Located
	away, videoIn, subIn := "", "", ""
	for _, f := range folders {
		v, awayV, errV := f.find(videoRel)
		s, awayS, errS := f.find(subRel)
		switch {
		case errV != nil || errS != nil:
			if awayV || awayS {
				away = f.Name
			}
			if errV == nil {
				videoIn = f.Name
			}
			if errS == nil {
				subIn = f.Name
			}
		case found.Folder == "":
			found = Located{Folder: f.Name, Video: v, Sub: s}
		case !sameFile(found.Video, v) || !sameFile(found.Sub, s):
			return Located{}, fmt.Errorf("%w: %s and %s both hold %s and %s, and HolyArrs doesn't say which copy this is; give the copies different names, such as with the quality in the name",
				ErrTwoCopies, found.Folder, f.Name, videoRel, subRel)
		}
	}
	if found.Folder != "" {
		return found, nil
	}
	if away != "" {
		return Located{}, fmt.Errorf("%w: %s can't be read or is empty, and no other approved folder holds %s and %s", errFolderAway, away, videoRel, subRel)
	}
	if videoIn != "" && subIn != "" {
		return Located{}, fmt.Errorf("%w, as while HolyArrs moves a title: %s is in %s and %s in %s", errMoving, videoRel, videoIn, subRel, subIn)
	}
	names := make([]string, len(folders))
	for i, f := range folders {
		names[i] = f.Name
	}
	return Located{}, fmt.Errorf("%w: %s and %s are not both in %s; approve the Library folder that holds them",
		ErrNotFound, videoRel, subRel, strings.Join(names, ", "))
}

// locateIn is locate for a file of a title. When HolyArrs lists another file
// at the same path, one of the two may be in a folder that isn't approved, and
// the copy found is maybe the wrong one, so neither is used.
func locateIn(folders []Folder, files []FileView, videoRel, subRel string) (Located, error) {
	n := 0
	for _, f := range files {
		if f.RelativePath == videoRel {
			n++
		}
	}
	if n > 1 {
		return Located{}, fmt.Errorf("%w: HolyArrs has %d files at %s, and doesn't say which folder holds which; give them different names, such as with the quality in the name",
			ErrTwoCopies, n, videoRel)
	}
	return locate(folders, videoRel, subRel)
}

// away says whether err, from looking for a file in f, is because f can't be
// read for now, such as a NAS that is away: the disk fails, or the folder is
// gone, or empty as an unmounted mount point is.
func (f Folder) away(err error) bool {
	switch {
	case err == nil:
		return false
	case diskError(err):
		return true
	}
	d, err := os.Open(f.Path)
	if err != nil {
		return true
	}
	defer d.Close()
	_, err = d.Readdirnames(1)
	return err != nil // io.EOF when it is empty
}

// find is inside for a path in f, and says whether f is away when it isn't
// found. A folder that comes back between the two looks isn't away any more,
// so the file is looked for once more.
func (f Folder) find(rel string) (full string, away bool, err error) {
	for range 2 {
		if full, err = inside(f.Path, rel); err == nil || f.away(err) {
			return full, err != nil, err
		}
	}
	return "", false, err
}

// mayHold says whether the folder of that name has a file at rel, or may have
// one: it is away, or what is there can't be read.
func mayHold(folders []Folder, name, rel string) bool {
	for _, f := range folders {
		if f.Name == name {
			_, away, err := f.find(rel)
			return away || !errors.Is(err, fs.ErrNotExist)
		}
	}
	return true
}

// sameFile says whether two paths are one file, such as in a folder approved
// twice.
func sameFile(a, b string) bool {
	x, errX := os.Stat(a)
	y, errY := os.Stat(b)
	return errX == nil && errY == nil && os.SameFile(x, y)
}

// safeRel accepts a relative slash path that stays inside its folder.
func safeRel(rel string) bool {
	if rel == "" || strings.Contains(rel, `\`) || path.IsAbs(rel) {
		return false
	}
	c := path.Clean(rel)
	return c != "." && c != ".." && !strings.HasPrefix(c, "../")
}

// inside returns the real path of rel under base when it is a regular file
// whose real location is still under base's real location.
func inside(base, rel string) (string, error) {
	realBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		return "", err
	}
	full, err := filepath.EvalSymlinks(filepath.Join(base, filepath.FromSlash(path.Clean(rel))))
	if err != nil {
		return "", err
	}
	if full != realBase && !strings.HasPrefix(full, strings.TrimRight(realBase, string(filepath.Separator))+string(filepath.Separator)) {
		return "", errors.New("it leads outside the folder")
	}
	fi, err := os.Stat(full)
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", errors.New("it is not a file")
	}
	return full, nil
}
