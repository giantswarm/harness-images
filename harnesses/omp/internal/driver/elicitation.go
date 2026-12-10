package driver

import (
	"context"
	"sync"
)

// The MCP elicitation actions a URL elicitation is answered with.
const (
	ElicitationAccept  = "accept"
	ElicitationDecline = "decline"
	ElicitationCancel  = "cancel"
)

// URLElicitationRequest is an MCP server's URL mode elicitation, such as a
// sign-in link. The URL is never given to the model.
type URLElicitationRequest struct {
	ID            string
	Server        string
	Message       string
	URL           string
	ElicitationID string
}

// Elicitation is an MCP server's URL mode elicitation the adapter's bridge
// holds a tool call of omp's open for until the driver answers it.
type Elicitation struct {
	request *URLElicitationRequest
	answer  chan string
	once    sync.Once
}

// NewElicitation returns an elicitation of request, unanswered.
func NewElicitation(request *URLElicitationRequest) *Elicitation {
	return &Elicitation{request: request, answer: make(chan string, 1)}
}

// Request is what the person would be asked.
func (e *Elicitation) Request() *URLElicitationRequest { return e.request }

// Answer gives the bridge the action, once; a later answer is dropped.
func (e *Elicitation) Answer(action string) {
	e.once.Do(func() { e.answer <- action })
}

// Wait returns the action, or cancel when ctx ends first: omp stopped
// waiting for the call.
func (e *Elicitation) Wait(ctx context.Context) string {
	select {
	case action := <-e.answer:
		return action
	case <-ctx.Done():
		return ElicitationCancel
	}
}
