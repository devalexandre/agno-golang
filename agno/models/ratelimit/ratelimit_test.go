package ratelimit

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/devalexandre/agno-golang/agno/models"
)

type slowModel struct {
	running, peak atomic.Int32
}

func (m *slowModel) Invoke(context.Context, []models.Message, ...models.Option) (*models.MessageResponse, error) {
	now := m.running.Add(1)
	defer m.running.Add(-1)
	for {
		p := m.peak.Load()
		if now <= p || m.peak.CompareAndSwap(p, now) {
			break
		}
	}
	time.Sleep(20 * time.Millisecond)
	return &models.MessageResponse{Content: "ok"}, nil
}
func (m *slowModel) AInvoke(ctx context.Context, msgs []models.Message, opts ...models.Option) (<-chan *models.MessageResponse, <-chan error) {
	out, errs := make(chan *models.MessageResponse, 1), make(chan error, 1)
	r, _ := m.Invoke(ctx, msgs, opts...)
	out <- r
	close(out)
	close(errs)
	return out, errs
}
func (m *slowModel) InvokeStream(context.Context, []models.Message, ...models.Option) error {
	return nil
}
func (m *slowModel) AInvokeStream(context.Context, []models.Message, ...models.Option) (<-chan *models.MessageResponse, <-chan error) {
	return nil, nil
}
func (m *slowModel) GetID() string { return "slow" }

func TestWrapCapsTheCallsInFlight(t *testing.T) {
	m := &slowModel{}
	limited := Wrap(m, New(Config{MaxInFlight: 2}))
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			if _, err := limited.Invoke(context.Background(), nil); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if m.peak.Load() != 2 {
		t.Fatalf("peak %d, want 2", m.peak.Load())
	}
	r := <-func() <-chan *models.MessageResponse { c, _ := limited.AInvoke(context.Background(), nil); return c }()
	if r == nil || r.Content != "ok" {
		t.Fatalf("AInvoke: %+v", r)
	}
}

func TestRequestsPerMinuteSpacesTheRequests(t *testing.T) {
	l := New(Config{RequestsPerMinute: 600, Burst: 1}) // one every 100ms
	start := time.Now()
	for range 3 {
		release, err := l.Acquire(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		release()
	}
	if d := time.Since(start); d < 180*time.Millisecond {
		t.Fatalf("3 requests took %v, want about 200ms", d)
	}
}

func TestAcquireStopsWithTheContext(t *testing.T) {
	l := New(Config{MaxInFlight: 1})
	release, _ := l.Acquire(context.Background())
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := l.Acquire(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
}

func TestTransportRetriesAfterTooManyRequests(t *testing.T) {
	var calls atomic.Int32
	var bodies []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		mu.Unlock()
		if calls.Add(1) < 3 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		io.WriteString(w, "answer")
	}))
	defer srv.Close()

	client := NewHTTPClient(New(Config{MaxInFlight: 1}))
	resp, err := client.Post(srv.URL, "application/json", strings.NewReader(`{"q":1}`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(b) != "answer" || calls.Load() != 3 {
		t.Fatalf("status %d body %q calls %d", resp.StatusCode, b, calls.Load())
	}
	for _, body := range bodies {
		if body != `{"q":1}` {
			t.Fatalf("a retry lost the body: %q", bodies)
		}
	}
	// The slot was given back when the body was closed.
	resp, err = client.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
}

func TestRetryAfter(t *testing.T) {
	if d := retryAfter("2", 0); d != 2*time.Second {
		t.Fatal(d)
	}
	if d := retryAfter("", 2); d != 4*time.Second {
		t.Fatal(d)
	}
	if d := retryAfter("", 10); d != 30*time.Second {
		t.Fatal(d)
	}
}
