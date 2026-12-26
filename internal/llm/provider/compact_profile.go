package provider

import (
	"context"
	"strings"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/message"
)

// compactProfileProvider applies the compact profile (config.CompactProfileActive)
// at request time:
//
//   - only the core tools (config.CompactProfileCoreTools) are sent, so the tool
//     schemas fit a small window; the rest stays reachable through tool_search;
//   - when the model printed its tool calls as text (<tool_call>{json}</tool_call>)
//     and returned no native call, the calls are recovered (ParseTextToolCalls).
//
// When the profile is inactive the wrapper is a pass-through. The decision is
// taken per request, so a configuration change applies on the next turn. The
// matching short system prompt is chosen by prompt.BuildPrompt with the same
// config.CompactProfileActive decision.
type compactProfileProvider struct {
	inner Provider
	agent config.AgentName
}

// agentNamer is implemented by providers that know the agent role they serve.
type agentNamer interface {
	providerAgentName() string
}

func (p *baseProvider[C]) providerAgentName() string { return p.options.agent }

// wrapCompactProfile wraps p with the compact profile handling.
func wrapCompactProfile(p Provider) Provider {
	var agent string
	if n, ok := p.(agentNamer); ok {
		agent = n.providerAgentName()
	}
	return &compactProfileProvider{inner: p, agent: config.AgentName(agent)}
}

func (c *compactProfileProvider) providerAgentName() string { return string(c.agent) }

func (c *compactProfileProvider) Model() models.Model { return c.inner.Model() }

func (c *compactProfileProvider) nativeWebSearchActive() bool {
	return NativeWebSearchActiveFor(c.inner, string(c.agent))
}

func (c *compactProfileProvider) active() bool {
	return config.CompactProfileActive(c.agent, c.inner.Model())
}

func (c *compactProfileProvider) SendMessages(ctx context.Context, msgs []message.Message, ts []tools.BaseTool) (*ProviderResponse, error) {
	if !c.active() {
		return c.inner.SendMessages(ctx, msgs, ts)
	}
	resp, err := c.inner.SendMessages(ctx, msgs, compactProfileTools(ts))
	if err == nil {
		recoverTextToolCalls(resp, ts)
	}
	return resp, err
}

func (c *compactProfileProvider) StreamResponse(ctx context.Context, msgs []message.Message, ts []tools.BaseTool) <-chan ProviderEvent {
	if !c.active() {
		return c.inner.StreamResponse(ctx, msgs, ts)
	}
	in := c.inner.StreamResponse(ctx, msgs, compactProfileTools(ts))
	if len(ts) == 0 {
		return in
	}
	out := make(chan ProviderEvent)
	go func() {
		defer close(out)
		for ev := range in {
			if ev.Type == EventComplete {
				recoverTextToolCalls(ev.Response, ts)
			}
			select {
			case out <- ev:
			case <-ctx.Done():
				// The consumer is gone: drain so the inner stream can finish.
				for range in {
				}
				return
			}
		}
	}()
	return out
}

// compactProfileTools keeps the core tools of ts, in their original order.
// When none of them is present (an agent with a custom tool set) ts is kept
// whole rather than leaving the model without tools.
func compactProfileTools(ts []tools.BaseTool) []tools.BaseTool {
	if len(ts) == 0 {
		return ts
	}
	core := make(map[string]bool)
	for _, n := range config.CompactProfileCoreTools() {
		core[n] = true
	}
	out := make([]tools.BaseTool, 0, len(core))
	for _, t := range ts {
		if t != nil && core[t.Info().Name] {
			out = append(out, t)
		}
	}
	if len(out) == 0 {
		return ts
	}
	return out
}

// recoverTextToolCalls turns <tool_call> text blocks into native tool calls
// when the response has none. Only names of tools the agent has are accepted.
func recoverTextToolCalls(resp *ProviderResponse, ts []tools.BaseTool) {
	if resp == nil || len(resp.ToolCalls) > 0 || len(ts) == 0 || !strings.Contains(resp.Content, "<tool_call>") {
		return
	}
	allowed := make(map[string]bool, len(ts))
	for _, t := range ts {
		if t != nil {
			allowed[t.Info().Name] = true
		}
	}
	calls, rest := ParseTextToolCalls(resp.Content, allowed)
	if len(calls) == 0 {
		return
	}
	logging.Debug("Recovered tool calls printed as text", "count", len(calls))
	resp.ToolCalls = calls
	resp.Content = rest
	resp.FinishReason = message.FinishReasonToolUse
}
