// Package ratelimit keeps the calls to a model provider within its limits when
// many goroutines share it: the members of an async team, agents serving
// requests in parallel, tool calls running at the same time.
//
// A Limiter caps how many requests start per minute and how many run at once.
// Share one Limiter among everything that calls the same provider, either by
// wrapping the model with Wrap, which works with any model, or by giving the
// provider's HTTP client a Transport, which counts every HTTP request (the
// rounds of a tool loop included) and waits and retries when the provider
// answers 429 Too Many Requests.
package ratelimit

import (
	"context"
	"io"
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// Config sets the limits. A zero field sets no limit.
type Config struct {
	// RequestsPerMinute caps how many requests start in a minute.
	RequestsPerMinute float64
	// Burst lets this many requests start at once before the rate applies.
	// Defaults to one second's worth of requests, at least 1.
	Burst int
	// MaxInFlight caps how many requests run at the same time.
	MaxInFlight int
}

// Limiter makes requests wait for their turn. It is safe for concurrent use.
type Limiter struct {
	rate  *rate.Limiter
	slots chan struct{}
}

// New returns a Limiter with the limits of cfg.
func New(cfg Config) *Limiter {
	l := &Limiter{}
	if cfg.RequestsPerMinute > 0 {
		burst := cfg.Burst
		if burst <= 0 {
			burst = max(1, int(math.Ceil(cfg.RequestsPerMinute/60)))
		}
		l.rate = rate.NewLimiter(rate.Limit(cfg.RequestsPerMinute/60), burst)
	}
	if cfg.MaxInFlight > 0 {
		l.slots = make(chan struct{}, cfg.MaxInFlight)
	}
	return l
}

// Acquire waits until a request may start, or ctx is done. Call release when
// the request ended.
func (l *Limiter) Acquire(ctx context.Context) (release func(), err error) {
	if l == nil {
		return func() {}, nil
	}
	if l.slots != nil {
		select {
		case l.slots <- struct{}{}:
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		}
	}
	free := func() {
		if l.slots != nil {
			<-l.slots
		}
	}
	if l.rate != nil {
		if err := l.rate.Wait(ctx); err != nil {
			free()
			return nil, err
		}
	}
	var once sync.Once
	return func() { once.Do(free) }, nil
}

// Transport is an http.RoundTripper that waits for the Limiter before each
// request, and on 429 Too Many Requests waits as the provider says
// (Retry-After) and tries again. A request stays in flight until its response
// body is closed, so a streamed answer holds its slot while it streams.
type Transport struct {
	// Base sends the requests. Defaults to http.DefaultTransport.
	Base http.RoundTripper
	// Limiter is the limit shared with the other callers of the provider.
	Limiter *Limiter
	// MaxRetries is how many times a request answered with 429 is tried
	// again. Defaults to 3; set a negative value to never retry.
	MaxRetries int
}

// NewHTTPClient returns an HTTP client whose requests go through a Transport
// with l.
func NewHTTPClient(l *Limiter) *http.Client {
	return &http.Client{Transport: &Transport{Limiter: l}}
}

// RoundTrip implements http.RoundTripper.
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.Base
	if base == nil {
		base = http.DefaultTransport
	}
	retries := t.MaxRetries
	if retries == 0 {
		retries = 3
	}
	for attempt := 0; ; attempt++ {
		release, err := t.Limiter.Acquire(req.Context())
		if err != nil {
			return nil, err
		}
		resp, err := base.RoundTrip(req)
		if err != nil {
			release()
			return nil, err
		}
		if resp.StatusCode != http.StatusTooManyRequests || attempt >= retries || (req.Body != nil && req.GetBody == nil) {
			resp.Body = &releasingBody{ReadCloser: resp.Body, release: release}
			return resp, nil
		}
		wait := retryAfter(resp.Header.Get("Retry-After"), attempt)
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		resp.Body.Close()
		release()
		select {
		case <-time.After(wait):
		case <-req.Context().Done():
			return nil, context.Cause(req.Context())
		}
		if req, err = rewind(req); err != nil {
			return nil, err
		}
	}
}

// rewind gives a request its body again, to send it once more.
func rewind(req *http.Request) (*http.Request, error) {
	if req.Body == nil || req.GetBody == nil {
		return req, nil
	}
	body, err := req.GetBody()
	if err != nil {
		return nil, err
	}
	again := req.Clone(req.Context())
	again.Body = body
	return again, nil
}

// retryAfter reads Retry-After, in seconds or as a date. Without it the wait
// doubles from one second on each attempt, up to 30 seconds.
func retryAfter(header string, attempt int) time.Duration {
	if s, err := strconv.Atoi(header); err == nil && s >= 0 {
		return time.Duration(s) * time.Second
	}
	if at, err := http.ParseTime(header); err == nil {
		return max(time.Until(at), 0)
	}
	return min(time.Second<<attempt, 30*time.Second)
}

type releasingBody struct {
	io.ReadCloser
	release func()
}

func (b *releasingBody) Close() error {
	err := b.ReadCloser.Close()
	b.release()
	return err
}
