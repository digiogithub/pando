package provider

import (
	"context"
	"errors"
	"testing"

	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/message"
	"github.com/digiogithub/pando/pkg/extension"
)

// gateClient is a ProviderClient that records whether it was reached.
type gateClient struct{ reached int }

func (c *gateClient) send(context.Context, []message.Message, []tools.BaseTool) (*ProviderResponse, error) {
	c.reached++
	return &ProviderResponse{}, nil
}

func (c *gateClient) stream(context.Context, []message.Message, []tools.BaseTool) <-chan ProviderEvent {
	c.reached++
	ch := make(chan ProviderEvent)
	close(ch)
	return ch
}

// TestAClosedGateRefusesModelCalls: every model call passes through the base
// provider, so a closed gate stops titles, summaries and judges as well as the
// agent turn, and the upstream is never reached.
func TestAClosedGateRefusesModelCalls(t *testing.T) {
	SetGate(func(context.Context) error {
		return &extension.GateClosedError{State: extension.GateState{Reason: "signin_required"}}
	})
	t.Cleanup(func() { SetGate(nil) })

	client := &gateClient{}
	p := &baseProvider[*gateClient]{client: client}

	if _, err := p.SendMessages(context.Background(), nil, nil); !errors.Is(err, extension.ErrGateClosed) {
		t.Errorf("SendMessages error = %v, want the gate refusal", err)
	}
	ev, ok := <-p.StreamResponse(context.Background(), nil, nil)
	if !ok || ev.Type != EventError || !errors.Is(ev.Error, extension.ErrGateClosed) {
		t.Errorf("StreamResponse event = %+v (open=%v), want one error event carrying the gate refusal", ev, ok)
	}
	if client.reached != 0 {
		t.Errorf("the upstream client was reached %d times with the gate closed", client.reached)
	}
}

// TestNoGateLeavesModelCallsAlone: a host without a gate reaches the client.
func TestNoGateLeavesModelCallsAlone(t *testing.T) {
	SetGate(nil)
	client := &gateClient{}
	p := &baseProvider[*gateClient]{client: client}
	if _, err := p.SendMessages(context.Background(), nil, nil); err != nil {
		t.Fatalf("SendMessages: %v", err)
	}
	if client.reached != 1 {
		t.Errorf("client reached %d times, want 1", client.reached)
	}
}
