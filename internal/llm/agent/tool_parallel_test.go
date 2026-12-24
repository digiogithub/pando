package agent

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/message"
	"github.com/digiogithub/pando/internal/permission"
	"github.com/digiogithub/pando/internal/pubsub"
)

// execRecorder logs tool starts/ends and tracks peak concurrency.
type execRecorder struct {
	mu      sync.Mutex
	log     []string
	running atomic.Int32
	peak    atomic.Int32
}

func (r *execRecorder) add(s string) {
	r.mu.Lock()
	r.log = append(r.log, s)
	r.mu.Unlock()
}

func (r *execRecorder) index(s string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, v := range r.log {
		if v == s {
			return i
		}
	}
	return -1
}

// fakeTool is a configurable tool for the executor tests.
type fakeTool struct {
	name string
	rec  *execRecorder
	run  func(ctx context.Context, call tools.ToolCall) (tools.ToolResponse, error)
}

func (f *fakeTool) Info() tools.ToolInfo {
	return tools.ToolInfo{Name: f.name, Parameters: map[string]any{}}
}

func (f *fakeTool) Run(ctx context.Context, call tools.ToolCall) (tools.ToolResponse, error) {
	if f.rec != nil {
		n := f.rec.running.Add(1)
		for {
			p := f.rec.peak.Load()
			if n <= p || f.rec.peak.CompareAndSwap(p, n) {
				break
			}
		}
		f.rec.add("start:" + call.ID)
		defer func() {
			f.rec.add("end:" + call.ID)
			f.rec.running.Add(-1)
		}()
	}
	if f.run != nil {
		return f.run(ctx, call)
	}
	return tools.NewTextResponse("ok:" + call.ID), nil
}

func sleepRun(d time.Duration) func(context.Context, tools.ToolCall) (tools.ToolResponse, error) {
	return func(ctx context.Context, call tools.ToolCall) (tools.ToolResponse, error) {
		select {
		case <-time.After(d):
		case <-ctx.Done():
			return tools.ToolResponse{}, ctx.Err()
		}
		return tools.NewTextResponse("ok:" + call.ID), nil
	}
}

func newExecTestAgent(ts ...tools.BaseTool) *agent {
	return &agent{
		Broker:            pubsub.NewBroker[AgentEvent](),
		steeringQueue:     make(map[string][]steeringMessage),
		runStatusMessages: make(map[string][]string),
		messages:          newSteeringMockMessages(),
		tools:             ts,
	}
}

func calls(spec ...string) []message.ToolCall {
	out := make([]message.ToolCall, 0, len(spec))
	for i, name := range spec {
		out = append(out, message.ToolCall{ID: fmt.Sprintf("c%d", i), Name: name, Input: "{}"})
	}
	return out
}

func runExec(t *testing.T, ctx context.Context, a *agent, tc []message.ToolCall) ([]message.ToolResult, []string, *message.Message) {
	t.Helper()
	eventCh := make(chan AgentEvent, 256)
	msg := &message.Message{ID: "m1", SessionID: "s1"}
	results := a.executeToolCalls(ctx, ctx, "exec-test-session", msg, tc, eventCh, 0, 0, 0)
	close(eventCh)
	var order []string
	for ev := range eventCh {
		if ev.Type == AgentEventTypeToolResult && ev.ToolResult != nil {
			order = append(order, ev.ToolResult.ToolCallID)
		}
	}
	return results, order, msg
}

func TestExecuteToolCalls_ParallelSafeCallsOverlapAndKeepOrder(t *testing.T) {
	t.Setenv(parallelToolCallsEnv, "")
	rec := &execRecorder{}
	var arrived atomic.Int32
	// Every call waits until all four are running: this only completes when
	// they really overlap.
	barrier := func(ctx context.Context, call tools.ToolCall) (tools.ToolResponse, error) {
		arrived.Add(1)
		deadline := time.After(3 * time.Second)
		for arrived.Load() < 4 {
			select {
			case <-deadline:
				return tools.NewTextErrorResponse("no overlap"), nil
			case <-time.After(time.Millisecond):
			}
		}
		// Finish in reverse order of IDs to make ordering non-trivial.
		if call.ID == "c0" {
			time.Sleep(30 * time.Millisecond)
		}
		return tools.NewTextResponse("ok:" + call.ID), nil
	}
	a := newExecTestAgent(
		&fakeTool{name: tools.ViewToolName, rec: rec, run: barrier},
		&fakeTool{name: tools.GrepToolName, rec: rec, run: barrier},
		&fakeTool{name: tools.GlobToolName, rec: rec, run: barrier},
		&fakeTool{name: tools.LSToolName, rec: rec, run: barrier},
	)
	tc := calls(tools.ViewToolName, tools.GrepToolName, tools.GlobToolName, tools.LSToolName)
	results, order, _ := runExec(t, context.Background(), a, tc)

	for i, r := range results {
		want := fmt.Sprintf("c%d", i)
		if r.ToolCallID != want || r.IsError || r.Content != "ok:"+want {
			t.Fatalf("result %d = %+v, want ok for %s", i, r, want)
		}
	}
	if strings.Join(order, ",") != "c0,c1,c2,c3" {
		t.Fatalf("event order = %v, want call order", order)
	}
	if p := rec.peak.Load(); p != 4 {
		t.Fatalf("peak concurrency = %d, want 4", p)
	}
}

func TestExecuteToolCalls_WriteToolIsABarrier(t *testing.T) {
	t.Setenv(parallelToolCallsEnv, "")
	rec := &execRecorder{}
	a := newExecTestAgent(
		&fakeTool{name: tools.ViewToolName, rec: rec, run: sleepRun(40 * time.Millisecond)},
		&fakeTool{name: tools.GrepToolName, rec: rec, run: sleepRun(40 * time.Millisecond)},
		&fakeTool{name: tools.WriteToolName, rec: rec, run: sleepRun(20 * time.Millisecond)},
	)
	tc := calls(tools.ViewToolName, tools.GrepToolName, tools.WriteToolName, tools.ViewToolName, tools.GrepToolName)
	results, order, _ := runExec(t, context.Background(), a, tc)

	if strings.Join(order, ",") != "c0,c1,c2,c3,c4" {
		t.Fatalf("event order = %v", order)
	}
	for i, r := range results {
		if r.IsError || r.ToolCallID != fmt.Sprintf("c%d", i) {
			t.Fatalf("result %d = %+v", i, r)
		}
	}
	ws := rec.index("start:c2")
	we := rec.index("end:c2")
	for _, before := range []string{"end:c0", "end:c1"} {
		if rec.index(before) > ws {
			t.Fatalf("write started before %s: %v", before, rec.log)
		}
	}
	for _, after := range []string{"start:c3", "start:c4"} {
		if rec.index(after) < we {
			t.Fatalf("%s ran before the write ended: %v", after, rec.log)
		}
	}
	if p := rec.peak.Load(); p != 2 {
		t.Fatalf("peak concurrency = %d, want 2 (the read pairs overlap, the write runs alone)", p)
	}
}

func TestExecuteToolCalls_CancellationStopsInFlightAndSkipsRest(t *testing.T) {
	t.Setenv(parallelToolCallsEnv, "")
	var started atomic.Int32
	var writeRan atomic.Bool
	block := func(ctx context.Context, call tools.ToolCall) (tools.ToolResponse, error) {
		started.Add(1)
		<-ctx.Done()
		return tools.ToolResponse{}, ctx.Err()
	}
	a := newExecTestAgent(
		&fakeTool{name: tools.ViewToolName, run: block},
		&fakeTool{name: tools.GrepToolName, run: block},
		&fakeTool{name: tools.WriteToolName, run: func(context.Context, tools.ToolCall) (tools.ToolResponse, error) {
			writeRan.Store(true)
			return tools.NewTextResponse("wrote"), nil
		}},
	)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for started.Load() < 2 {
			time.Sleep(time.Millisecond)
		}
		cancel()
	}()
	done := make(chan struct{})
	var results []message.ToolResult
	var msg *message.Message
	go func() {
		defer close(done)
		results, _, msg = runExec(t, ctx, a, calls(tools.ViewToolName, tools.GrepToolName, tools.WriteToolName))
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("executeToolCalls did not return after cancellation")
	}
	if writeRan.Load() {
		t.Fatal("the write after a cancelled batch must not run")
	}
	for i, r := range results {
		if !r.IsError {
			t.Fatalf("result %d = %+v, want an error after cancellation", i, r)
		}
	}
	if results[2].Content != "Tool execution canceled by user" {
		t.Fatalf("write result = %q", results[2].Content)
	}
	if msg.FinishReason() != message.FinishReasonCanceled {
		t.Fatalf("finish reason = %q, want canceled", msg.FinishReason())
	}
}

func TestExecuteToolCalls_PanicInOneCallDoesNotBreakOthers(t *testing.T) {
	t.Setenv(parallelToolCallsEnv, "")
	a := newExecTestAgent(
		&fakeTool{name: tools.ViewToolName, run: func(context.Context, tools.ToolCall) (tools.ToolResponse, error) {
			panic("boom")
		}},
		&fakeTool{name: tools.GrepToolName, run: sleepRun(10 * time.Millisecond)},
	)
	results, order, _ := runExec(t, context.Background(), a, calls(tools.ViewToolName, tools.GrepToolName, tools.ViewToolName))
	if strings.Join(order, ",") != "c0,c1,c2" {
		t.Fatalf("event order = %v", order)
	}
	if !results[0].IsError || !strings.Contains(results[0].Content, "panic") {
		t.Fatalf("panicking call result = %+v", results[0])
	}
	if results[1].IsError || results[1].Content != "ok:c1" {
		t.Fatalf("sibling call result = %+v", results[1])
	}
	if !results[2].IsError {
		t.Fatalf("second panicking call result = %+v", results[2])
	}
}

func TestExecuteToolCalls_KillSwitchRunsSerially(t *testing.T) {
	t.Setenv(parallelToolCallsEnv, "0")
	rec := &execRecorder{}
	a := newExecTestAgent(
		&fakeTool{name: tools.ViewToolName, rec: rec, run: sleepRun(15 * time.Millisecond)},
		&fakeTool{name: tools.GrepToolName, rec: rec, run: sleepRun(15 * time.Millisecond)},
	)
	runExec(t, context.Background(), a, calls(tools.ViewToolName, tools.GrepToolName, tools.ViewToolName))
	if p := rec.peak.Load(); p != 1 {
		t.Fatalf("peak concurrency = %d, want 1 with %s=0", p, parallelToolCallsEnv)
	}
}

func TestExecuteToolCalls_PermissionDeniedStopsLaterCalls(t *testing.T) {
	t.Setenv(parallelToolCallsEnv, "")
	var viewRan atomic.Bool
	a := newExecTestAgent(
		&fakeTool{name: tools.BashToolName, run: func(context.Context, tools.ToolCall) (tools.ToolResponse, error) {
			return tools.ToolResponse{}, permission.ErrorPermissionDenied
		}},
		&fakeTool{name: tools.ViewToolName, run: func(context.Context, tools.ToolCall) (tools.ToolResponse, error) {
			viewRan.Store(true)
			return tools.NewTextResponse("x"), nil
		}},
	)
	results, order, msg := runExec(t, context.Background(), a, calls(tools.BashToolName, tools.ViewToolName, tools.ViewToolName))
	if viewRan.Load() {
		t.Fatal("calls after a denied permission must not run")
	}
	if results[0].Content != "Permission denied" || results[1].Content != "Tool execution canceled by user" || results[2].Content != "Tool execution canceled by user" {
		t.Fatalf("results = %+v", results)
	}
	if strings.Join(order, ",") != "c0,c1,c2" {
		t.Fatalf("event order = %v", order)
	}
	if msg.FinishReason() != message.FinishReasonPermissionDenied {
		t.Fatalf("finish reason = %q", msg.FinishReason())
	}
}

func TestExecuteToolCalls_UnknownToolIsSequentialAndReported(t *testing.T) {
	t.Setenv(parallelToolCallsEnv, "")
	a := newExecTestAgent(&fakeTool{name: tools.ViewToolName})
	results, _, _ := runExec(t, context.Background(), a, calls(tools.ViewToolName, "nope", tools.ViewToolName))
	if results[1].Content != "Tool not found: nope" || results[0].IsError || results[2].IsError {
		t.Fatalf("results = %+v", results)
	}
}

func TestIsParallelSafeTool(t *testing.T) {
	cases := []struct {
		tool tools.BaseTool
		want bool
	}{
		{nil, false},
		{&fakeTool{name: tools.ViewToolName}, true},
		{&fakeTool{name: tools.GrepToolName}, true},
		{&fakeTool{name: tools.BashToolName}, false},
		{&fakeTool{name: tools.WriteToolName}, false},
		{&fakeTool{name: tools.EditToolName}, false},
		{&fakeTool{name: tools.FetchToolName}, false}, // asks permission
		{&fakeTool{name: "mesnada_spawn_agent"}, false},
		{&mcpTool{mcpName: "srv"}, false},
	}
	for _, c := range cases {
		if got := isParallelSafeTool(c.tool); got != c.want {
			name := "<nil>"
			if c.tool != nil {
				if _, ok := c.tool.(*mcpTool); ok {
					name = "mcp"
				} else {
					name = c.tool.Info().Name
				}
			}
			t.Errorf("isParallelSafeTool(%s) = %v, want %v", name, got, c.want)
		}
	}
}

// precheckTool is a fakeTool that asks for permission on every call (like
// fetch and web_search) and reports whether that permission is pre-granted.
type precheckTool struct {
	fakeTool
	granted bool
	checks  atomic.Int32
}

func (p *precheckTool) PermissionPreGranted(context.Context, tools.ToolCall) bool {
	p.checks.Add(1)
	return p.granted
}

var _ tools.PermissionPrechecker = (*precheckTool)(nil)

func TestExecuteToolCalls_PreGrantedWebCallsRunInParallel(t *testing.T) {
	t.Setenv(parallelToolCallsEnv, "")
	rec := &execRecorder{}
	var arrived atomic.Int32
	barrier := func(ctx context.Context, call tools.ToolCall) (tools.ToolResponse, error) {
		arrived.Add(1)
		deadline := time.After(3 * time.Second)
		for arrived.Load() < 4 {
			select {
			case <-deadline:
				return tools.NewTextErrorResponse("no overlap"), nil
			case <-time.After(time.Millisecond):
			}
		}
		if call.ID == "c0" {
			time.Sleep(30 * time.Millisecond)
		}
		return tools.NewTextResponse("ok:" + call.ID), nil
	}
	search := &precheckTool{fakeTool: fakeTool{name: tools.WebSearchToolName, rec: rec, run: barrier}, granted: true}
	fetch := &precheckTool{fakeTool: fakeTool{name: tools.FetchToolName, rec: rec, run: barrier}, granted: true}
	a := newExecTestAgent(search, fetch)
	tc := calls(tools.WebSearchToolName, tools.WebSearchToolName, tools.FetchToolName, tools.WebSearchToolName)
	results, order, _ := runExec(t, context.Background(), a, tc)

	for i, r := range results {
		want := fmt.Sprintf("c%d", i)
		if r.ToolCallID != want || r.IsError || r.Content != "ok:"+want {
			t.Fatalf("result %d = %+v, want ok for %s", i, r, want)
		}
	}
	if strings.Join(order, ",") != "c0,c1,c2,c3" {
		t.Fatalf("event order = %v, want call order", order)
	}
	if p := rec.peak.Load(); p != 4 {
		t.Fatalf("peak concurrency = %d, want 4", p)
	}
}

func TestExecuteToolCalls_WebCallsNeedingAPromptStaySerial(t *testing.T) {
	t.Setenv(parallelToolCallsEnv, "")
	rec := &execRecorder{}
	search := &precheckTool{fakeTool: fakeTool{name: tools.WebSearchToolName, rec: rec, run: sleepRun(15 * time.Millisecond)}}
	fetch := &precheckTool{fakeTool: fakeTool{name: tools.FetchToolName, rec: rec, run: sleepRun(15 * time.Millisecond)}}
	a := newExecTestAgent(search, fetch)
	results, order, _ := runExec(t, context.Background(), a, calls(tools.WebSearchToolName, tools.FetchToolName, tools.WebSearchToolName))
	if p := rec.peak.Load(); p != 1 {
		t.Fatalf("peak concurrency = %d, want 1 when every call would prompt", p)
	}
	if strings.Join(order, ",") != "c0,c1,c2" {
		t.Fatalf("event order = %v", order)
	}
	for i, r := range results {
		if r.IsError {
			t.Fatalf("result %d = %+v", i, r)
		}
	}
}

func TestExecuteToolCalls_PreGrantedCallsRespectTheKillSwitch(t *testing.T) {
	t.Setenv(parallelToolCallsEnv, "0")
	rec := &execRecorder{}
	search := &precheckTool{fakeTool: fakeTool{name: tools.WebSearchToolName, rec: rec, run: sleepRun(15 * time.Millisecond)}, granted: true}
	a := newExecTestAgent(search)
	runExec(t, context.Background(), a, calls(tools.WebSearchToolName, tools.WebSearchToolName))
	if p := rec.peak.Load(); p != 1 {
		t.Fatalf("peak concurrency = %d, want 1 with %s=0", p, parallelToolCallsEnv)
	}
}

// A call that would prompt is a barrier between pre-granted ones, and its
// denial still cancels every call after it.
func TestExecuteToolCalls_DeniedWebCallBetweenPreGrantedOnes(t *testing.T) {
	t.Setenv(parallelToolCallsEnv, "")
	rec := &execRecorder{}
	fetch := &precheckTool{fakeTool: fakeTool{name: tools.FetchToolName, rec: rec, run: sleepRun(20 * time.Millisecond)}, granted: true}
	search := &precheckTool{fakeTool: fakeTool{name: tools.WebSearchToolName, rec: rec, run: func(context.Context, tools.ToolCall) (tools.ToolResponse, error) {
		return tools.ToolResponse{}, permission.ErrorPermissionDenied
	}}}
	a := newExecTestAgent(fetch, search)
	tc := calls(tools.FetchToolName, tools.FetchToolName, tools.WebSearchToolName, tools.FetchToolName)
	results, order, msg := runExec(t, context.Background(), a, tc)

	if strings.Join(order, ",") != "c0,c1,c2,c3" {
		t.Fatalf("event order = %v", order)
	}
	if results[0].IsError || results[1].IsError {
		t.Fatalf("pre-granted calls before the denial = %+v, %+v", results[0], results[1])
	}
	if results[2].Content != "Permission denied" || results[3].Content != "Tool execution canceled by user" {
		t.Fatalf("results = %+v", results)
	}
	if rec.index("start:c3") != -1 {
		t.Fatalf("the call after a denial must not run: %v", rec.log)
	}
	if ds := rec.index("start:c2"); rec.index("end:c0") > ds || rec.index("end:c1") > ds {
		t.Fatalf("the prompting call started before the pre-granted ones ended: %v", rec.log)
	}
	if p := rec.peak.Load(); p != 2 {
		t.Fatalf("peak concurrency = %d, want 2 (the pre-granted pair overlaps)", p)
	}
	if msg.FinishReason() != message.FinishReasonPermissionDenied {
		t.Fatalf("finish reason = %q", msg.FinishReason())
	}
}

func TestIsParallelSafeCall(t *testing.T) {
	ctx := context.Background()
	call := message.ToolCall{ID: "c0", Name: tools.FetchToolName, Input: "{}"}
	if !isParallelSafeCall(ctx, &fakeTool{name: tools.ViewToolName}, call) {
		t.Fatal("allowlisted tools stay parallel-safe")
	}
	if isParallelSafeCall(ctx, &fakeTool{name: tools.FetchToolName}, call) {
		t.Fatal("a fetch without a pre-check must stay sequential")
	}
	if isParallelSafeCall(ctx, &precheckTool{fakeTool: fakeTool{name: tools.FetchToolName}}, call) {
		t.Fatal("a fetch that would prompt must stay sequential")
	}
	if !isParallelSafeCall(ctx, &precheckTool{fakeTool: fakeTool{name: tools.FetchToolName}, granted: true}, call) {
		t.Fatal("a pre-granted fetch is parallel-safe")
	}
	if isParallelSafeCall(ctx, nil, call) || isParallelSafeCall(ctx, &mcpTool{mcpName: "srv"}, call) {
		t.Fatal("unknown and MCP tools stay sequential")
	}
}
