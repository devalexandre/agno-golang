// Package llamafile provides integration with Mozilla's llamafile, which packs a
// model and the llama.cpp server in one executable. The server exposes an
// OpenAI-compatible API, so it reuses the OpenAI-like implementation internally.
//
// Start the server before using the model:
//
//	sh ./model.llamafile --server --jinja --ctx-size 16384
//
// --jinja is needed for tool calling.
package llamafile

import (
	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/models/openai/like"
)

const (
	// DefaultBaseURL is the address a llamafile server listens on by default.
	DefaultBaseURL = "http://127.0.0.1:8080/v1"
	// EnvAPIKey holds the key of a server started with --api-key. Without that
	// flag the server does not require authentication.
	EnvAPIKey = "LLAMAFILE_API_KEY"
	// DefaultModel is a placeholder: the server answers with the model it was
	// started with, whatever the name in the request.
	DefaultModel = "LLaMA_CPP"
)

// NewLlamafileChat creates a new llamafile chat model. Options override the defaults
// (models.WithBaseURL, models.WithID, models.WithAPIKey, models.WithDefaultHeaders).
func NewLlamafileChat(options ...models.OptionClient) (models.AgnoModelInterface, error) {
	return like.NewPreset(like.Preset{
		BaseURL:        DefaultBaseURL,
		EnvAPIKey:      EnvAPIKey,
		DefaultModel:   DefaultModel,
		FallbackAPIKey: "no-key-required",
	}, options...)
}

// New is an alias of NewLlamafileChat.
func New(options ...models.OptionClient) (models.AgnoModelInterface, error) {
	return NewLlamafileChat(options...)
}
