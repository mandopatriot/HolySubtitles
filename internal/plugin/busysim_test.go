package plugin

import (
	"context"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// simServer is a Whisper server behind HolyArrs's proxy, in the time of a
// synctest bubble: one job at a time, first come first served, with GET
// /status. The proxy ends a connection 10 minutes after it began.
type simServer struct {
	keeps bool // goes on with an upload whose client is gone, queued or running

	mu    sync.Mutex
	queue []*simJob // the first one runs
	wake  chan struct{}
	stop  chan struct{}
	posts int
}

type simJob struct {
	name    string
	takes   time.Duration
	audio   float64
	gone    chan struct{} // closed when its client is gone
	done    chan struct{}
	running bool
}

const (
	simPiece = 25 * time.Second // what one piece takes the server
	simProxy = 10 * time.Minute
)

func newSimServer(keeps bool) *simServer {
	s := &simServer{keeps: keeps, wake: make(chan struct{}, 1), stop: make(chan struct{})}
	go s.work()
	return s
}

func (s *simServer) add(j *simJob) *simJob {
	j.done = make(chan struct{})
	s.mu.Lock()
	s.queue = append(s.queue, j)
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
	return j
}

func (s *simServer) work() {
	for {
		s.mu.Lock()
		var j *simJob
		if len(s.queue) > 0 {
			j = s.queue[0]
			j.running = true
		}
		s.mu.Unlock()
		if j == nil {
			select {
			case <-s.wake:
				continue
			case <-s.stop:
				return
			}
		}
		isGone := func() bool {
			select {
			case <-j.gone:
				return true
			default:
				return false
			}
		}
		if s.keeps || !isGone() {
			quit := j.gone
			if s.keeps {
				quit = nil
			}
			select {
			case <-time.After(j.takes):
			case <-quit:
			case <-s.stop:
				return
			}
		}
		s.mu.Lock()
		s.queue = s.queue[1:]
		s.mu.Unlock()
		close(j.done)
	}
}

// client sends films one after the other, the next one 2 s after an answer.
func (s *simServer) client(name string, takes time.Duration, films int) {
	for range films {
		j := s.add(&simJob{name: name, takes: takes, audio: 6250, gone: make(chan struct{})})
		select {
		case <-j.done:
		case <-s.stop:
			return
		}
		select {
		case <-time.After(2 * time.Second):
		case <-s.stop:
			return
		}
	}
}

func (s *simServer) RoundTrip(r *http.Request) (*http.Response, error) {
	say := func(body string) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	}
	if r.URL.Path == "/status" {
		s.mu.Lock()
		defer s.mu.Unlock()
		var ts []map[string]any
		for _, j := range s.queue {
			state := "queued"
			if j.running {
				state = "active"
			}
			ts = append(ts, task(j.name, state, j.audio))
		}
		if ts == nil {
			ts = []map[string]any{}
		}
		return say(statusBody(ts, 1<<10))
	}
	cut := time.After(simProxy)
	_, bound, _ := strings.Cut(r.Header.Get("Content-Type"), "boundary=")
	p, err := multipart.NewReader(r.Body, bound).NextPart()
	if err != nil {
		return nil, err
	}
	io.Copy(io.Discard, p)
	io.Copy(io.Discard, r.Body)
	r.Body.Close()
	gone := make(chan struct{})
	j := s.add(&simJob{name: p.FileName(), takes: simPiece, audio: 120, gone: gone})
	s.mu.Lock()
	s.posts++
	s.mu.Unlock()
	select {
	case <-j.done:
		return say(busyOK)
	case <-cut:
		close(gone)
		return nil, io.ErrUnexpectedEOF
	case <-r.Context().Done():
		close(gone)
		return nil, r.Context().Err()
	}
}

type simRun struct {
	err   error
	took  time.Duration
	posts int
}

// simUpload sends one piece to the server, at from, while clients send films.
func simUpload(t *testing.T, keeps bool, from time.Duration, clients []time.Duration, films int) (run simRun) {
	file := windowFile(t, []byte("mka"))
	synctest.Test(t, func(t *testing.T) {
		s := newSimServer(keeps)
		for i, takes := range clients {
			go s.client(string(rune('A'+i))+".mkv", takes, films)
			synctest.Wait()
		}
		time.Sleep(from)
		w := newWhisper("http://whisper.test")
		w.HTTP.Transport = s
		w.Logf = func(string, ...any) {}
		began := time.Now()
		_, err := w.Transcribe(context.Background(), file, "en")
		run = simRun{err, time.Since(began), s.posts}
		close(s.stop)
		synctest.Wait()
	})
	return run
}

// A piece sent at any time gets its turn behind another client's film, also
// when that client has a list and sends the next film 2 s after an answer.
// Only a queue that always holds more than 10 minutes of work ahead of it
// can't be waited out; it ends at the cap.
func TestUploadGetsItsTurn(t *testing.T) {
	m := time.Minute
	for _, c := range []struct {
		name    string
		clients []time.Duration
		films   int
		within  time.Duration // 0: never answered
	}{
		{"one film of an hour", []time.Duration{60 * m}, 1, 64 * m},
		{"a list of short films", []time.Duration{5 * m}, 1000, 6 * m},
		{"a list of films", []time.Duration{25 * m}, 1000, 48 * m},
		{"two lists", []time.Duration{12 * m, 12 * m}, 1000, 0},
	} {
		for _, keeps := range []bool{false, true} {
			for from := 7 * time.Second; from < c.clients[0]; from += c.clients[0] / 40 {
				r := simUpload(t, keeps, from, c.clients, c.films)
				switch {
				case c.within == 0:
					if !errors.Is(r.err, errASRTimeout) || r.took > busyWaitMax+m {
						t.Errorf("%s, sent %s in: %v after %s; want a timeout at the cap", c.name, from, r.err, r.took)
					}
				case r.err != nil || r.took > c.within:
					t.Errorf("%s, sent %s in: %v after %s and %d uploads; want an answer within %s", c.name, from, r.err, r.took, r.posts, c.within)
				}
			}
		}
	}
}
