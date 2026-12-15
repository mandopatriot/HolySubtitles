package plugin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// subgen (github.com/McCloudS/subgen) answers as its subgen.py does:
// GET /asr with 200 and a JSON list holding a note, POST /asr with its
// asr_json (text, a language code, and segments without words or
// confidence; no length), failures as 200 with a status, and
// /detect-language with the code and name but no confidence.

const subgenGetBody = `["You accessed this request incorrectly via a GET request. See https://github.com/McCloudS/subgen for proper configuration"]`

func TestReadySubgen(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, subgenGetBody)
	}))
	defer srv.Close()
	if err := newWhisper(srv.URL).Ready(context.Background()); err != nil {
		t.Errorf("subgen's GET /asr: %v", err)
	}
}

func TestParseSubgenAnswer(t *testing.T) {
	tr, err := parseTranscript(fixture(t, "subgen_asr_json.json"))
	if err != nil {
		t.Fatal(err)
	}
	// Phrases only, the length unknown, sure of the language it heard; the
	// APPEND credit line is not speech and goes.
	if tr.Language != "en" || tr.Probability != 1 || tr.Duration != 0 || tr.Words || tr.WordTiming != nil || len(tr.Segments) != 3 || !tr.Subgen {
		t.Fatalf("%+v", tr)
	}
	for _, s := range tr.Segments {
		if strings.Contains(s.Text, "whisperAI") || s.NoSpeechProb != nil || s.AvgLogprob != nil || len(s.Words) != 0 {
			t.Errorf("segment %+v", s)
		}
	}
	if tr.Segments[2].Start != 61.32 || tr.Segments[2].Text != "I'm sorry, the train was late." {
		t.Errorf("last segment %+v", tr.Segments[2])
	}
	// No speech: subgen still names the language, with no segments.
	if tr, err := parseTranscript([]byte(`{"text": "", "language": "en", "segments": []}`)); err != nil || tr.Probability != 0 || len(tr.Segments) != 0 {
		t.Errorf("silent window: %v, %+v", err, tr)
	}
	// Only a line that starts the credit is dropped.
	if tr, err := parseTranscript([]byte(`{"language": "en", "segments": [{"start": 1, "end": 2, "text": "He said: Transcribed by whisperAI with care."}]}`)); err != nil || len(tr.Segments) != 1 {
		t.Errorf("speech quoting it: %v, %+v", err, tr)
	}
}

// fakeSubgen answers POST /asr with the bodies in turn (status 200 each),
// then with the fixture.
type fakeSubgen struct {
	t      *testing.T
	bodies []string
	calls  atomic.Int32
}

func (f *fakeSubgen) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		io.WriteString(w, subgenGetBody)
		return
	}
	io.Copy(io.Discard, r.Body)
	n := int(f.calls.Add(1))
	w.Header().Set("Content-Type", "application/json")
	if n <= len(f.bodies) {
		io.WriteString(w, f.bodies[n-1])
		return
	}
	w.Write(fixture(f.t, "subgen_asr_json.json"))
}

func subgenWhisper(t *testing.T, f *fakeSubgen) (*Whisper, func() []string) {
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	w := newWhisper(srv.URL)
	w.RetryWait = 10 * time.Millisecond
	var mu sync.Mutex
	var logs []string
	w.Logf = func(f string, a ...any) { mu.Lock(); logs = append(logs, fmt.Sprintf(f, a...)); mu.Unlock() }
	return w, func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), logs...) }
}

// subgen answers a failed transcription with 200 and a status: never read
// as a window that heard nothing.
func TestTranscribeSubgenStatus(t *testing.T) {
	ctx := withUploadName(context.Background(), "subtitle 7, window 3 of 12")
	fail := `{"status": "error", "task_id": "asr-1", "message": "ASR processing failed: CUDA out of memory"}`

	// Failed twice: the window is lost, as to a 5xx, and both are logged.
	f := &fakeSubgen{t: t, bodies: []string{fail, fail}}
	w, logs := subgenWhisper(t, f)
	_, err := w.Transcribe(ctx, windowFile(t, []byte("mka")), "en")
	if !errors.Is(err, errASRFailed) || errors.Is(err, errASRTimeout) || f.calls.Load() != 2 {
		t.Fatalf("%v after %d calls; want errASRFailed after 2", err, f.calls.Load())
	}
	if l := logs(); len(l) != 2 || !strings.Contains(l[0], "window 3 of 12") || !strings.Contains(l[0], "CUDA out of memory") || !strings.Contains(l[1], "too") {
		t.Errorf("logs %q", l)
	}

	// Failed once: the second try is used.
	f = &fakeSubgen{t: t, bodies: []string{fail}}
	w, _ = subgenWhisper(t, f)
	if tr, err := w.Transcribe(ctx, windowFile(t, []byte("mka")), "en"); err != nil || len(tr.Segments) != 3 {
		t.Errorf("failed once: %v, %+v", err, tr)
	}

	// Its own time limit: a timeout, not sent again.
	f = &fakeSubgen{t: t, bodies: []string{`{"status": "timeout", "task_id": "asr-1", "message": "ASR processing timed out after 18000 seconds"}`}}
	w, _ = subgenWhisper(t, f)
	if _, err := w.Transcribe(ctx, windowFile(t, []byte("mka")), "en"); !errors.Is(err, errASRTimeout) || f.calls.Load() != 1 || !strings.Contains(err.Error(), "18000 seconds") {
		t.Errorf("timeout: %v after %d calls", err, f.calls.Load())
	}

	// An empty upload, or any other status-only body, can't be used either.
	for _, body := range []string{`{"status": "error", "message": "Audio file is empty"}`, `{"status": "busy"}`, `["x"]`} {
		f = &fakeSubgen{t: t, bodies: []string{body, body}}
		w, _ = subgenWhisper(t, f)
		if _, err := w.Transcribe(ctx, windowFile(t, []byte("mka")), "en"); !errors.Is(err, ErrASR) {
			t.Errorf("%s: %v", body, err)
		}
	}
}

// subgen names the language with no confidence: the first such answer
// stops language checks, logged once, and nothing more is sent.
func TestDetectSubgen(t *testing.T) {
	var calls atomic.Int32
	answer := `{"detected_language": "Unknown", "language_code": "und", "status": "error"}`
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		calls.Add(1)
		mu.Lock()
		defer mu.Unlock()
		io.WriteString(w, answer)
	}))
	defer srv.Close()
	w := newWhisper(srv.URL)
	var logs []string
	w.Logf = func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }
	file := windowFile(t, []byte("mka"))

	// Its error answer ("und") is a failed check, and checks go on.
	if _, _, err := w.DetectLanguage(context.Background(), file); !errors.Is(err, ErrASR) || errors.Is(err, errNoConfidence) || w.noDetect.Load() {
		t.Errorf("error answer: %v", err)
	}
	mu.Lock()
	answer = `{"detected_language": "English", "language_code": "en"}`
	mu.Unlock()
	for i := range 3 {
		if _, _, err := w.DetectLanguage(context.Background(), file); !errors.Is(err, errNoConfidence) || !errors.Is(err, ErrASR) {
			t.Errorf("check %d: %v", i, err)
		}
	}
	if calls.Load() != 2 || len(logs) != 1 || !strings.Contains(logs[0], "no confidence") || !strings.Contains(logs[0], "untagged") {
		t.Errorf("%d calls, logs %q", calls.Load(), logs)
	}
}

func TestParseDetectionSubgen(t *testing.T) {
	for body, noConf := range map[string]bool{
		`{"detected_language": "English", "language_code": "en"}`:                     true,
		`{"detected_language": "French", "language_code": "fr"}`:                      true,
		`{"detected_language": "Unknown", "language_code": "und", "status": "error"}`: false,
		`{"detected_language": "Unknown", "language_code": "und"}`:                    false,
	} {
		_, _, err := parseDetection([]byte(body))
		if err == nil || errors.Is(err, errNoConfidence) != noConf || !errors.Is(err, ErrASR) {
			t.Errorf("%s: %v", body, err)
		}
	}
}

// An answer holding only subgen's APPEND line heard nothing.
func TestParseSubgenCreditOnly(t *testing.T) {
	tr, err := parseTranscript([]byte(`{"text": "Transcribed by whisperAI with faster-whisper (large-v3) on 14 Dec 2026 - 18:02:41", "language": "en", "segments": [{"id": 0, "start": 5.0, "end": 7.5, "text": "Transcribed by whisperAI with faster-whisper (large-v3) on 14 Dec 2026 - 18:02:41"}]}`))
	if err != nil || len(tr.Segments) != 0 || tr.Probability != 0 {
		t.Errorf("credit only: %v, %+v", err, tr)
	}
}

// Only subgen's shape is marked Subgen: the other servers' answers, and
// answers that differ from subgen's in one way, keep the phrase minimum.
func TestSubgenShape(t *testing.T) {
	for _, f := range []string{"whisper_asr_json.json", "whisper_asr_webservice.json", "whisper_parakeet_words.json", "whisper_v1_verbose.json"} {
		tr, err := parseTranscript(fixture(t, f))
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if tr.Subgen {
			t.Errorf("%s read as subgen's", f)
		}
	}
	for _, c := range []struct {
		body   string
		subgen bool
	}{
		{`{"language": "en", "segments": [{"start": 1, "end": 2, "text": "Hello there."}]}`, true},
		{`{"language": "en", "segments": []}`, true},
		{`{"language": "english", "segments": [{"start": 1, "end": 2, "text": "Hello there."}]}`, false},
		{`{"language": "en", "language_probability": 0.9, "segments": [{"start": 1, "end": 2, "text": "Hello there."}]}`, false},
		{`{"language": "en", "duration": 90, "segments": [{"start": 1, "end": 2, "text": "Hello there."}]}`, false},
		{`{"language": "en", "video_duration_sec": 90, "segments": [{"start": 1, "end": 2, "text": "Hello there."}]}`, false},
		{`{"language": "en", "segments": [{"start": 1, "end": 2, "text": "Hello there.", "avg_logprob": -0.2}]}`, false},
		{`{"language": "en", "segments": [{"start": 1, "end": 2, "text": "Hello there.", "no_speech_prob": 0.1}]}`, false},
		{`{"language": "en", "segments": [{"start": 1, "end": 2, "text": "Hello", "words": [{"start": 1, "end": 2, "word": "Hello"}]}]}`, false},
		{`{"language": "en", "segments": [{"start": 1, "end": 2, "text": "Hello"}], "words": [{"start": 1, "end": 2, "word": "Hello"}]}`, false},
	} {
		tr, err := parseTranscript([]byte(c.body))
		if err != nil {
			t.Fatalf("%s: %v", c.body, err)
		}
		if tr.Subgen != c.subgen {
			t.Errorf("%s: subgen %t, want %t", c.body, tr.Subgen, c.subgen)
		}
	}
}
