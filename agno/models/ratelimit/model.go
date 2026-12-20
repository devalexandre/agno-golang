package ratelimit

import (
	"context"

	"github.com/devalexandre/agno-golang/agno/models"
)

// Wrap returns m with its calls waiting for l. Give the wrapped model to every
// agent and team that should share the limit. A call counts once however many
// requests it makes (a tool loop makes several): to count each request, give
// the provider's HTTP client a Transport instead.
func Wrap(m models.AgnoModelInterface, l *Limiter) models.AgnoModelInterface {
	return &limited{model: m, limiter: l}
}

type limited struct {
	model   models.AgnoModelInterface
	limiter *Limiter
}

func (w *limited) GetID() string { return w.model.GetID() }

// GetClientOptions gives the options of the wrapped model, when it has them.
func (w *limited) GetClientOptions() *models.ClientOptions {
	if m, ok := w.model.(interface{ GetClientOptions() *models.ClientOptions }); ok {
		return m.GetClientOptions()
	}
	return nil
}

// Unwrap returns the wrapped model.
func (w *limited) Unwrap() models.AgnoModelInterface { return w.model }

func (w *limited) Invoke(ctx context.Context, messages []models.Message, options ...models.Option) (*models.MessageResponse, error) {
	release, err := w.limiter.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	return w.model.Invoke(ctx, messages, options...)
}

func (w *limited) InvokeStream(ctx context.Context, messages []models.Message, options ...models.Option) error {
	release, err := w.limiter.Acquire(ctx)
	if err != nil {
		return err
	}
	defer release()
	return w.model.InvokeStream(ctx, messages, options...)
}

func (w *limited) AInvoke(ctx context.Context, messages []models.Message, options ...models.Option) (<-chan *models.MessageResponse, <-chan error) {
	return w.async(ctx, func() (<-chan *models.MessageResponse, <-chan error) {
		return w.model.AInvoke(ctx, messages, options...)
	})
}

func (w *limited) AInvokeStream(ctx context.Context, messages []models.Message, options ...models.Option) (<-chan *models.MessageResponse, <-chan error) {
	return w.async(ctx, func() (<-chan *models.MessageResponse, <-chan error) {
		return w.model.AInvokeStream(ctx, messages, options...)
	})
}

// async waits for a turn, then passes on what the call sends until both of its
// channels are closed.
func (w *limited) async(ctx context.Context, call func() (<-chan *models.MessageResponse, <-chan error)) (<-chan *models.MessageResponse, <-chan error) {
	out := make(chan *models.MessageResponse)
	errs := make(chan error, 1)
	go func() {
		defer close(out)
		defer close(errs)
		release, err := w.limiter.Acquire(ctx)
		if err != nil {
			errs <- err
			return
		}
		defer release()
		resps, cerrs := call()
		for resps != nil || cerrs != nil {
			select {
			case r, ok := <-resps:
				if !ok {
					resps = nil
					continue
				}
				out <- r
			case e, ok := <-cerrs:
				if !ok {
					cerrs = nil
					continue
				}
				errs <- e
				// The caller reads one error; keep draining the call.
				for range cerrs {
				}
				cerrs = nil
			}
		}
	}()
	return out, errs
}
