package plugin

import (
	"errors"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
)

// Setting defaults. They match holyarrs-plugin.json; manifest_test checks both.
const (
	defThresholdEpisodes = 96
	defThresholdMovies   = 86 // for scores from before HolyArrs 1.4.0
	defThresholdMovies14 = 97 // for HolyArrs 1.4.0's scores
	defJobs              = 1
	defJobTimeoutMinutes = 180
	defTranscribe        = true
	defSync              = true
	defRecheckSynced     = false
	defTurnDown          = false
)

// Setting limits.
const (
	minThreshold, maxThreshold   = 0, 101 // 101: never skip by score
	minJobs, maxJobs             = 1, 4
	minTimeoutMin, maxTimeoutMin = 1, 1440
)

// Settings is what the owner set on the plugin's settings sheet.
type Settings struct {
	ASRURL string // "" until the owner sets it
	// ASRURLBad: something is set there that isn't an address.
	ASRURLBad bool
	// APIKey is sent with every call to the server (api_key); "" sends
	// none. It is never logged.
	APIKey string
	// LibraryPaths is where the server finds each Library folder, by the
	// plugin's name for it; nil uploads everything.
	LibraryPaths      map[string]string
	ThresholdEpisodes int
	ThresholdMovies   int // movies scored before HolyArrs 1.4.0
	ThresholdMovies14 int // movies scored by HolyArrs 1.4.0 and newer
	Jobs              int
	JobTimeoutMinutes int
	CheckTitles       []int64
	CheckTitlesRaw    string // the saved text, to run a list only once
	CheckOnly         bool
	Transcribe        bool // be a subtitle site that writes subtitles from the audio
	Sync              bool // line up saved subtitles
	// RecheckSynced lets subtitles this plugin synced be checked again.
	RecheckSynced bool
	// TurnDown turns down a fetched subtitle that doesn't match the speech
	// or ends early, so HolyArrs looks for another.
	TurnDown bool
	// RefreshList offers the refresh list's actions (refresh.go).
	RefreshList bool
}

// readSettings reads HOLYARRS_PLUGIN_SETTING_<KEY> from getenv. A value that
// is missing, unreadable or out of range falls back to its default; each
// problem is returned as a line for the log.
func readSettings(getenv func(string) string) (Settings, []string) {
	var warn []string
	get := func(key string) string {
		return strings.TrimSpace(getenv("HOLYARRS_PLUGIN_SETTING_" + strings.ToUpper(key)))
	}
	num := func(key string, def, lo, hi int) int {
		v := get(key)
		if v == "" {
			return def
		}
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f != math.Trunc(f) || f < float64(lo) || f > float64(hi) {
			warn = append(warn, fmt.Sprintf("setting %s=%q is not a whole number from %d to %d; using %d", key, v, lo, hi, def))
			return def
		}
		return int(f)
	}
	nWarn := len(warn)
	movies14 := num("threshold_movies_v14", defThresholdMovies14, minThreshold, maxThreshold)
	movies14Bad := len(warn) > nWarn // fell back to 97: not a 97 left alone
	s := Settings{
		ThresholdEpisodes: num("threshold_episodes", defThresholdEpisodes, minThreshold, maxThreshold),
		ThresholdMovies:   num("threshold_movies", defThresholdMovies, minThreshold, maxThreshold),
		ThresholdMovies14: movies14,
		Jobs:              num("jobs", defJobs, minJobs, maxJobs),
		JobTimeoutMinutes: num("job_timeout_minutes", defJobTimeoutMinutes, minTimeoutMin, maxTimeoutMin),
	}
	// An owner who set the old movie threshold to 101 ("check every
	// subtitle") before 1.5.0 split it keeps checking every movie subtitle
	// on HolyArrs 1.4's scores too. HolyArrs fills in defaults, so a new
	// setting left alone reads as its default: 97 here follows an old 101.
	// Any other value of the new setting is the owner's own and is kept, and
	// an unreadable one, which already fell back to 97 with a warning, is
	// not carried over.
	if s.ThresholdMovies == maxThreshold && s.ThresholdMovies14 == defThresholdMovies14 && !movies14Bad {
		s.ThresholdMovies14 = maxThreshold
		warn = append(warn, fmt.Sprintf("setting threshold_movies is %d (check every subtitle) and threshold_movies_v14 is at its default %d, so %d is used for HolyArrs 1.4 scores too; set threshold_movies_v14 to another value to change that",
			maxThreshold, defThresholdMovies14, maxThreshold))
	}
	if u := strings.TrimRight(get("asr_url"), "/"); u != "" {
		// The calls' paths are added to the address, so a ? or # in it, also
		// a bare one, would take them out of the path.
		p, err := url.Parse(u)
		if err != nil || (p.Scheme != "http" && p.Scheme != "https") || p.Hostname() == "" || p.User != nil || strings.ContainsAny(u, "?#") {
			if strings.ContainsAny(u, "@?#") {
				u = "(not shown: it may hold a password, which the plugin can't send)"
			}
			s.ASRURLBad = true
			warn = append(warn, fmt.Sprintf("setting asr_url=%q is not an http or https address such as http://whisper.example.lan:9000", u))
		} else {
			// As the calls carry it, which keyTransport compares with:
			// Http://, a space or an accent goes out written otherwise.
			p.Host = strings.TrimSuffix(p.Host, ":")
			s.ASRURL = p.String()
		}
	}
	s.APIKey = get("api_key")
	paths, badPaths := parseLibraryPaths(get("library_paths"))
	s.LibraryPaths, warn = paths, append(warn, badPaths...)
	toggle := func(key string, def bool) bool {
		switch v := strings.ToLower(get(key)); v {
		case "":
			return def
		case "true":
			return true
		case "false":
			return false
		default:
			warn = append(warn, fmt.Sprintf("setting %s=%q is not true or false; using %t", key, v, def))
			return def
		}
	}
	s.CheckOnly = toggle("check_only", false)
	s.Transcribe = toggle("transcribe", defTranscribe)
	s.Sync = toggle("sync", defSync)
	s.RecheckSynced = toggle("recheck_synced", defRecheckSynced)
	s.TurnDown = toggle("turn_down_misfits", defTurnDown)
	s.RefreshList = toggle("refresh_from_list", false)
	s.CheckTitlesRaw = get("check_titles")
	ids, bad := parseTitleIDs(s.CheckTitlesRaw)
	s.CheckTitles = ids
	for _, b := range bad {
		warn = append(warn, fmt.Sprintf("setting check_titles: %q is not a title id; left out", b))
	}
	return s, warn
}

// noServer is what the title's page says when there is no address to use.
func (s Settings) noServer() string {
	if s.ASRURLBad {
		return "The Whisper server address in this plugin's settings can't be used. Write it like http://whisper.example.lan:9000, with no user name, ? or #."
	}
	return "Set the Whisper server address in this plugin's settings first."
}

// needsName reports whether addr is one HolyArrs lets no plugin reach,
// whatever the owner allows: an IP address in any form, or localhost. It is
// only said, never refused, in case HolyArrs changes that.
func needsName(addr string) bool {
	u, err := url.Parse(addr)
	if err != nil || u.Hostname() == "" {
		return false
	}
	h := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if strings.Contains(h, ":") {
		return true // IPv6
	}
	last := h[strings.LastIndexByte(h, '.')+1:]
	// 192.168.1.5, and the forms 3232235781 and 0xc0a80105.
	return last == "localhost" || strings.Trim(last, "0123456789") == "" || strings.HasPrefix(last, "0x")
}

// notReady is what the log says when the server doesn't answer at the start.
func (s Settings) notReady(err error) string {
	switch {
	case errors.Is(err, errASRKey):
		return fmt.Sprintf("%v; jobs wait until it answers", err)
	case needsName(s.ASRURL):
		return fmt.Sprintf("%v; jobs wait: HolyArrs lets no plugin reach an IP address or localhost, so give the server a name, and set it in the Whisper server address and under Also allow your own server", err)
	}
	return fmt.Sprintf("%v; jobs wait and try when they run (add the server's name and port under Also allow your own server)", err)
}

// parseTitleIDs reads "12, 34 ,12" as [12 34]: positive ids, each once, in
// order. Anything else is returned in bad.
func parseTitleIDs(s string) (ids []int64, bad []string) {
	seen := map[int64]bool{}
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == ';' || r == '\t' }) {
		id, err := strconv.ParseInt(f, 10, 64)
		if err != nil || id <= 0 {
			bad = append(bad, f)
			continue
		}
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids, bad
}
