package plugin

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

// keyServer stands in for a server with API_KEY set: every route answers 401
// without the right X-API-Key, and fw answers the rest. It records the paths
// that came with the key.
type keyServer struct {
	key string
	fw  *fakeWhisper
	mu  sync.Mutex
	ok  map[string]int
}

func (k *keyServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-API-Key") != k.key {
		http.Error(w, `{"detail":"Unauthorized: Valid API key required"}`, http.StatusUnauthorized)
		return
	}
	k.mu.Lock()
	k.ok[r.URL.Path]++
	k.mu.Unlock()
	switch r.URL.Path {
	case "/status":
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"tasks":[]}`))
		return
	case "/detect-language":
		w.Write([]byte(`{"detected_language":"en","language":"en","confidence":0.97}`))
		return
	}
	k.fw.ServeHTTP(w, r)
}

// With api_key set, every call carries it: the ready check, an upload,
// a language check and /status.
func TestAPIKeySent(t *testing.T) {
	ks := &keyServer{key: "s3cret-key", fw: &fakeWhisper{t: t}, ok: map[string]int{}}
	srv := httptest.NewServer(ks)
	t.Cleanup(srv.Close)
	w := newWhisper(srv.URL).withKey("s3cret-key")
	w.RetryWait = 10 * time.Millisecond
	ctx := context.Background()
	if err := w.Ready(ctx); err != nil {
		t.Fatalf("ready: %v", err)
	}
	audio := bytes.Repeat([]byte("mka!"), 5000)
	if tr, err := w.Transcribe(ctx, windowFile(t, audio), ""); err != nil || len(tr.Segments) == 0 {
		t.Fatalf("transcribe: %+v, %v", tr, err)
	}
	if _, _, err := w.DetectLanguage(ctx, windowFile(t, []byte("mka"))); err != nil {
		t.Fatalf("detect: %v", err)
	}
	w.serverBusy(ctx, "x", time.Second)
	ks.mu.Lock()
	defer ks.mu.Unlock()
	for _, p := range []string{"/asr", "/detect-language", "/status"} {
		if ks.ok[p] == 0 {
			t.Errorf("%s never came with the key: %v", p, ks.ok)
		}
	}
}

// The key goes along however the address is typed.
func TestAPIKeySentToTypedAddress(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != "s3cret-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write([]byte("ready"))
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	for _, u := range []string{"http://" + host, "Http://" + host + "/", "http://" + host + "/my whisper", "http://" + host + "/öffentlich/", "http://" + host + "/a%20b"} {
		s, warn := readSettings(env(map[string]string{"ASR_URL": u}))
		if err := newWhisper(s.ASRURL).withKey("s3cret-key").Ready(context.Background()); err != nil || len(warn) > 0 {
			t.Errorf("%s: %v, warnings %v", u, err, warn)
		}
	}
	if s, _ := readSettings(env(map[string]string{"ASR_URL": "http://whisper:"})); s.ASRURL != "http://whisper" {
		t.Errorf("a colon with no port: %q", s.ASRURL)
	}
}

// secretNamed is what HolyArrs's log takes for a secret with its value: it
// hides the word after it.
var secretNamed = regexp.MustCompile(`(?i)(key|token|password|secret)"?\s*[:=]`)

// Without the key, or with a wrong one, the ready check says what to set,
// and the key itself is never in the message.
func TestAPIKeyRefused(t *testing.T) {
	ks := &keyServer{key: "s3cret-key", fw: &fakeWhisper{t: t}, ok: map[string]int{}}
	srv := httptest.NewServer(ks)
	t.Cleanup(srv.Close)
	for _, key := range []string{"", "wrong-key"} {
		err := newWhisper(srv.URL).withKey(key).Ready(context.Background())
		if !errors.Is(err, errASRKey) || !strings.Contains(err.Error(), "the server wants an API key. Set Whisper API key") {
			t.Errorf("key %q: %v", key, err)
		}
		if key != "" && strings.Contains(err.Error(), key) {
			t.Errorf("the key is in the message: %v", err)
		}
		if secretNamed.MatchString(err.Error()) {
			t.Errorf("HolyArrs's log would hide a word of it: %v", err)
		}
	}
}

// A server that repeats the key in its answer doesn't get it into an error,
// which goes to the log, the page and HolyArrs.
func TestAPIKeyNotInErrors(t *testing.T) {
	code, body := 0, ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(code)
		w.Write([]byte(body))
	}))
	defer srv.Close()
	w := newWhisper(srv.URL).withKey("s3cret-key")
	w.RetryWait = time.Millisecond
	for _, c := range []struct {
		code int
		body string
	}{{500, "bad key s3cret-key"}, {403, "s3cret-key isn't it"}, {503, "s3cret-key"}, {200, `{"status": "error", "message": "bad key s3cret-key"}`}, {500, strings.Repeat("x", 295) + "s3cret-key"}, {500, "x" + strings.Repeat("é", 200)}} {
		code, body = c.code, c.body
		_, err := w.TranscribeChunk(context.Background(), windowFile(t, []byte("mka")), "en")
		for what, err := range map[string]error{"upload": err, "ready": w.Ready(context.Background())} {
			if err == nil || strings.Contains(err.Error(), "s3cr") || !utf8.ValidString(err.Error()) || strings.Contains(err.Error(), `\x`) {
				t.Errorf("%s, %d %.20q: %v", what, c.code, c.body, err)
			}
		}
	}
}

// A 403 is HolyArrs's proxy failing to connect, never a wrong key: it must
// not send the owner looking for one.
func TestForbiddenIsNoKeyError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }))
	defer srv.Close()
	err := newWhisper(srv.URL).withKey("s3cret-key").Ready(context.Background())
	if !errors.Is(err, ErrASR) || errors.Is(err, errASRKey) || strings.Contains(err.Error(), "API key") {
		t.Errorf("an empty 403: %v", err)
	}
}

// A redirect to another address isn't followed, so the key never gets there.
func TestAPIKeyNotRedirected(t *testing.T) {
	got := "not asked"
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("X-API-Key")
		w.Write([]byte("ready"))
	}))
	defer other.Close()
	srv := httptest.NewServer(http.RedirectHandler(other.URL+"/asr", http.StatusTemporaryRedirect))
	defer srv.Close()
	if err := newWhisper(srv.URL).withKey("s3cret-key").Ready(context.Background()); err == nil || !strings.Contains(err.Error(), "redirects to") || got != "not asked" || strings.Contains(err.Error(), "s3cret-key") {
		t.Errorf("the other server got key %q, %v", got, err)
	}
}

// A server with no API_KEY takes calls with or without one, as before.
func TestAPIKeyIgnoredWithoutServerKey(t *testing.T) {
	w := testWhisper(t, &fakeWhisper{t: t})
	w.withKey("unused")
	if err := w.Ready(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestReadAPIKeySetting(t *testing.T) {
	env := map[string]string{"HOLYARRS_PLUGIN_SETTING_API_KEY": "  k-123 \n"}
	s, warn := readSettings(func(k string) string { return env[k] })
	if s.APIKey != "k-123" || len(warn) != 0 {
		t.Errorf("key %q, warnings %v", s.APIKey, warn)
	}
	if s, _ := readSettings(func(string) string { return "" }); s.APIKey != "" {
		t.Errorf("unset: %q", s.APIKey)
	}
}
