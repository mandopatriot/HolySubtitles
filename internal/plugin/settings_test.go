package plugin

import (
	"reflect"
	"strings"
	"testing"
)

func env(m map[string]string) func(string) string {
	// m is keyed by the setting part, such as "JOBS".
	return func(k string) string { return m[strings.TrimPrefix(k, "HOLYARRS_PLUGIN_SETTING_")] }
}

func TestSettingsDefaults(t *testing.T) {
	s, warn := readSettings(env(nil))
	if len(warn) != 0 {
		t.Errorf("warnings %v", warn)
	}
	want := Settings{ThresholdEpisodes: 96, ThresholdMovies: 86, ThresholdMovies14: 97, Jobs: 1, JobTimeoutMinutes: 180, Transcribe: true, Sync: true}
	if !reflect.DeepEqual(s, want) {
		t.Errorf("got %+v, want %+v", s, want)
	}
}

func TestSettingsValues(t *testing.T) {
	s, warn := readSettings(env(map[string]string{
		"ASR_URL":             " http://whisper.example.lan:9000/ ",
		"THRESHOLD_EPISODES":  "90",
		"THRESHOLD_MOVIES":    "101",
		"JOBS":                "4",
		"JOB_TIMEOUT_MINUTES": "1440",
		"CHECK_TITLES":        "12, 34;12 x -3",
		"CHECK_ONLY":          "true",
	}))
	if s.ASRURL != "http://whisper.example.lan:9000" || s.ThresholdEpisodes != 90 || s.ThresholdMovies != 101 || s.ThresholdMovies14 != 101 ||
		s.Jobs != 4 || s.JobTimeoutMinutes != 1440 || !s.CheckOnly {
		t.Errorf("got %+v", s)
	}
	if !reflect.DeepEqual(s.CheckTitles, []int64{12, 34}) || s.CheckTitlesRaw != "12, 34;12 x -3" {
		t.Errorf("check_titles = %v (%q)", s.CheckTitles, s.CheckTitlesRaw)
	}
	if len(warn) != 3 { // "x", "-3", and 101 carried over to threshold_movies_v14
		t.Errorf("warnings %v, want 3", warn)
	}
}

// An old movie threshold of 101 ("check every subtitle") carries over to
// the HolyArrs 1.4 one while that is at its default; HolyArrs sends the
// default for a setting never saved, the same as one saved at it.
func TestSettingsMovies101CarriesOver(t *testing.T) {
	for _, c := range []struct {
		name       string
		old, v14   string
		want, w14  int
		carriedLog bool
	}{
		{"101, new left at its default", "101", "97", 101, 101, true},
		{"101, new not sent", "101", "", 101, 101, true},
		{"101, new set by the owner", "101", "90", 101, 90, false},
		{"101, new set to 101 too", "101", "101", 101, 101, false},
		{"101, new set to 98", "101", "98", 101, 98, false},
		{"101, new unreadable: 97 with its warning", "101", "abc", 101, 97, false},
		{"101, new not whole: 97 with its warning", "101", "98.5", 101, 97, false},
		{"101, new out of range: 97 with its warning", "101", "102", 101, 97, false},
		{"default 86", "86", "97", 86, 97, false},
		{"100", "100", "97", 100, 97, false},
		{"0", "0", "97", 0, 97, false},
		{"out of range falls back to 86", "102", "97", 86, 97, false},
		{"nothing sent", "", "", 86, 97, false},
	} {
		s, warn := readSettings(env(map[string]string{"THRESHOLD_MOVIES": c.old, "THRESHOLD_MOVIES_V14": c.v14}))
		if s.ThresholdMovies != c.want || s.ThresholdMovies14 != c.w14 {
			t.Errorf("%s: movies %d, 1.4 %d; want %d, %d", c.name, s.ThresholdMovies, s.ThresholdMovies14, c.want, c.w14)
		}
		all := strings.Join(warn, "\n")
		logged := strings.Contains(all, "is used for HolyArrs 1.4 scores too")
		if logged != c.carriedLog {
			t.Errorf("%s: carry-over logged %t, want %t (%v)", c.name, logged, c.carriedLog, warn)
		}
		// An unreadable new value warns about itself, and only once.
		if bad := strings.Contains(c.name, "with its warning"); bad != (strings.Count(all, "setting threshold_movies_v14=") == 1) {
			t.Errorf("%s: warnings %v", c.name, warn)
		}
	}
}

func TestSettingsOutOfRange(t *testing.T) {
	for _, c := range []struct{ key, val string }{
		{"THRESHOLD_EPISODES", "-1"}, {"THRESHOLD_EPISODES", "102"}, {"THRESHOLD_MOVIES", "85.5"},
		{"JOBS", "0"}, {"JOBS", "5"}, {"JOB_TIMEOUT_MINUTES", "0"}, {"JOB_TIMEOUT_MINUTES", "1441"},
		{"JOBS", "two"}, {"JOBS", "NaN"}, {"CHECK_ONLY", "yes"}, {"TRANSCRIBE", "on"}, {"SYNC", "1"},
		{"ASR_URL", "whisper:9000"}, {"ASR_URL", "ftp://whisper"}, {"ASR_URL", "http://u:p@whisper:9000"}, {"ASR_URL", "http://w:9000/?a=1"},
		{"ASR_URL", "http://w:9000?"}, {"ASR_URL", "http://w:9000/?"}, {"ASR_URL", "http://w:9000/#"}, {"ASR_URL", "http://w:9000/#a"},
	} {
		s, warn := readSettings(env(map[string]string{c.key: c.val}))
		def := defaults()
		if c.key == "ASR_URL" { // none, and noted that what is set can't be used
			def, _ = readSettings(env(map[string]string{"ASR_URL": "whisper"}))
		}
		if len(warn) != 1 || !reflect.DeepEqual(s, def) || s.ASRURL != "" {
			t.Errorf("%s=%q: got %+v, warnings %v; want defaults and one warning", c.key, c.val, s, warn)
		}
	}
}

// A password in the server address never reaches the log.
func TestSettingsHidesPassword(t *testing.T) {
	for _, u := range []string{"http://user:hunter2@whisper:9000", "http://user:hunter2@whisper:90x0", "user:hunter2@whisper", "http://whisper:9000/?password=hunter2", "http://whisper:9000/#hunter2"} {
		if _, warn := readSettings(env(map[string]string{"ASR_URL": u})); len(warn) != 1 || strings.Contains(warn[0], "hunter2") || !strings.Contains(warn[0], "password") {
			t.Errorf("%s: warnings %v", u, warn)
		}
	}
}

// An address without a host can't be used, port or not.
func TestSettingsAddressWithoutHost(t *testing.T) {
	for _, u := range []string{"http://", "http://:", "http://:9000", "https://:9000/whisper"} {
		if s, warn := readSettings(env(map[string]string{"ASR_URL": u})); !s.ASRURLBad || s.ASRURL != "" || len(warn) != 1 {
			t.Errorf("%s: address %q, bad %v, warnings %v", u, s.ASRURL, s.ASRURLBad, warn)
		}
	}
}

func TestSettingsEdges(t *testing.T) {
	for _, c := range []struct {
		key, val string
		get      func(Settings) int
		want     int
	}{
		{"THRESHOLD_EPISODES", "0", func(s Settings) int { return s.ThresholdEpisodes }, 0},
		{"THRESHOLD_MOVIES", "101", func(s Settings) int { return s.ThresholdMovies }, 101},
		{"THRESHOLD_MOVIES_V14", "0", func(s Settings) int { return s.ThresholdMovies14 }, 0},
		{"THRESHOLD_MOVIES_V14", "101", func(s Settings) int { return s.ThresholdMovies14 }, 101},
		{"JOBS", "1", func(s Settings) int { return s.Jobs }, 1},
		{"JOBS", "4.0", func(s Settings) int { return s.Jobs }, 4},
		{"JOB_TIMEOUT_MINUTES", "1", func(s Settings) int { return s.JobTimeoutMinutes }, 1},
	} {
		s, all := readSettings(env(map[string]string{c.key: c.val}))
		var warn []string // the 101 carry-over note is TestSettingsMovies101CarriesOver's
		for _, w := range all {
			if !strings.Contains(w, "is used for HolyArrs 1.4 scores too") {
				warn = append(warn, w)
			}
		}
		if got := c.get(s); got != c.want || len(warn) != 0 {
			t.Errorf("%s=%q: got %d (warnings %v), want %d", c.key, c.val, got, warn, c.want)
		}
	}
}

// The two jobs can be turned off one by one.
func TestSettingsToggles(t *testing.T) {
	s, warn := readSettings(env(map[string]string{"TRANSCRIBE": "false", "SYNC": "FALSE", "CHECK_ONLY": "True"}))
	if len(warn) != 0 || s.Transcribe || s.Sync || !s.CheckOnly {
		t.Errorf("got %+v, warnings %v", s, warn)
	}
	s, _ = readSettings(env(map[string]string{"TRANSCRIBE": "true", "SYNC": ""}))
	if !s.Transcribe || !s.Sync {
		t.Errorf("got %+v, want both on", s)
	}
}

// An address HolyArrs lets no plugin reach is named as the reason when the
// server doesn't answer, and only then.
func TestAddressNeedsName(t *testing.T) {
	for addr, want := range map[string]bool{
		"http://192.0.2.5:9000": true, "http://192.0.2.5.": true, "https://[2001:db8::5]:9000/whisper": true,
		"http://3221225989:9000": true, "http://0xc0000205": true, "http://localhost:9000": true, "http://Whisper.Localhost": true,
		"http://whisper:9000": false, "http://whisper.example.lan:9000": false, "http://whisper2": false, "http://10.example.lan": false, "http://:9000": false, "": false,
	} {
		if got := needsName(addr); got != want {
			t.Errorf("%q: %v, want %v", addr, got, want)
		}
		if got := strings.Contains(Settings{ASRURL: addr}.notReady(errASRDown), "give the server a name"); got != want {
			t.Errorf("%q: the log says so %v, want %v", addr, got, want)
		}
		if strings.Contains(Settings{ASRURL: addr}.notReady(errASRKey), "a name") {
			t.Errorf("%q: a server that wants a key was reached", addr)
		}
	}
}
