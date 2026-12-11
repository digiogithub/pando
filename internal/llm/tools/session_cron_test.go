package tools

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/digiogithub/pando/internal/permission"
	"github.com/digiogithub/pando/internal/sessioncron"
)

func cronTestSvc() *sessioncron.Service {
	return sessioncron.New(sessioncron.Options{
		IsBusy: func(string) bool { return false },
		Fire:   func(context.Context, sessioncron.Job) error { return nil },
	})
}

func cronCtx(session string) context.Context {
	return context.WithValue(context.Background(), SessionIDContextKey, session)
}

func runTool(t *testing.T, tool BaseTool, ctx context.Context, input string) ToolResponse {
	t.Helper()
	resp, err := tool.Run(ctx, ToolCall{Name: tool.Info().Name, Input: input})
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestCronToolsLifecycleAndIsolation(t *testing.T) {
	svc := cronTestSvc()
	get := func() *sessioncron.Service { return svc }
	create := &cronCreateTool{cronBase{svc: get}}
	list := &cronListTool{cronBase{svc: get}}
	del := &cronDeleteTool{cronBase{svc: get}}

	resp := runTool(t, create, cronCtx("s1"), `{"cron":"*/5 * * * *","prompt":"check build"}`)
	if resp.IsError || !strings.Contains(resp.Content, "every 5 minutes") {
		t.Fatalf("create: %+v", resp)
	}
	jobs := svc.List("s1")
	if len(jobs) != 1 || !jobs[0].Recurring {
		t.Fatalf("recurring should default to true: %+v", jobs)
	}
	id := jobs[0].ID

	if r := runTool(t, list, cronCtx("s2"), `{}`); !strings.Contains(r.Content, "No scheduled jobs") {
		t.Fatalf("other session must not see the job: %s", r.Content)
	}
	if r := runTool(t, list, cronCtx("s1"), `{}`); !strings.Contains(r.Content, id) {
		t.Fatalf("owner list lacks job: %s", r.Content)
	}
	if r := runTool(t, del, cronCtx("s2"), `{"id":"`+id+`"}`); !r.IsError {
		t.Fatal("another session deleted the job")
	}
	if r := runTool(t, del, cronCtx("s1"), `{"id":"`+id+`"}`); r.IsError {
		t.Fatalf("owner delete failed: %s", r.Content)
	}
}

func TestCronCreateValidation(t *testing.T) {
	svc := cronTestSvc()
	create := &cronCreateTool{cronBase{svc: func() *sessioncron.Service { return svc }}}
	for _, in := range []string{
		`{"cron":"bad","prompt":"x"}`,
		`{"cron":"*/5 * * * *","prompt":""}`,
		`{"cron":"0 0 30 2 *","prompt":"x"}`,
		`not json`,
	} {
		if r := runTool(t, create, cronCtx("s1"), in); !r.IsError {
			t.Errorf("expected error for %s", in)
		}
	}
	if r := runTool(t, create, context.Background(), `{"cron":"*/5 * * * *","prompt":"x"}`); !r.IsError {
		t.Error("expected error without a session")
	}
	off := &cronCreateTool{cronBase{svc: func() *sessioncron.Service { return nil }}}
	if r := runTool(t, off, cronCtx("s1"), `{"cron":"*/5 * * * *","prompt":"x"}`); !r.IsError {
		t.Error("expected error when the service is off")
	}
}

func TestScheduleWakeupClamps(t *testing.T) {
	svc := cronTestSvc()
	now := time.Now()
	w := &scheduleWakeupTool{cronBase{svc: func() *sessioncron.Service { return svc }, now: func() time.Time { return now }}}
	runTool(t, w, cronCtx("s1"), `{"delay_seconds":5,"prompt":"low"}`)
	runTool(t, w, cronCtx("s1"), `{"delay_seconds":99999,"prompt":"high"}`)
	jobs := svc.List("s1")
	if len(jobs) != 2 {
		t.Fatalf("jobs: %+v", jobs)
	}
	for _, j := range jobs {
		if j.Recurring {
			t.Fatal("wakeup must be one-shot")
		}
		d := j.At.Sub(now)
		if d != time.Minute && d != time.Hour {
			t.Fatalf("delay %v not clamped to 60 s / 3600 s", d)
		}
	}
}

func TestCronCreateRequiresPermission(t *testing.T) {
	svc := cronTestSvc()
	get := func() *sessioncron.Service { return svc }

	denyPerms := newAnsweringPermissions(t, func(p permission.Service, req permission.PermissionRequest) { p.Deny(req) })
	create := &cronCreateTool{cronBase{svc: get, permissions: denyPerms}}
	wake := &scheduleWakeupTool{cronBase{svc: get, permissions: denyPerms}}
	if r := runTool(t, create, cronCtx("s1"), `{"cron":"*/5 * * * *","prompt":"x"}`); !r.IsError || !strings.Contains(r.Content, "permission denied") {
		t.Fatalf("denied create must fail: %+v", r)
	}
	if r := runTool(t, wake, cronCtx("s1"), `{"delay_seconds":120,"prompt":"x"}`); !r.IsError || !strings.Contains(r.Content, "permission denied") {
		t.Fatalf("denied wakeup must fail: %+v", r)
	}
	if svc.Count("s1") != 0 {
		t.Fatal("a denied request must not create a job")
	}
	pub := denyPerms.Published()
	if len(pub) != 2 || pub[0].ToolName != CronCreateToolName || pub[1].ToolName != ScheduleWakeupToolName {
		t.Fatalf("both tools must go through the permission service: %+v", pub)
	}

	allowPerms := newAnsweringPermissions(t, func(p permission.Service, req permission.PermissionRequest) { p.Grant(req) })
	create = &cronCreateTool{cronBase{svc: get, permissions: allowPerms}}
	if r := runTool(t, create, cronCtx("s1"), `{"cron":"*/5 * * * *","prompt":"x"}`); r.IsError {
		t.Fatalf("approved create failed: %s", r.Content)
	}

	// Global auto-approve (yolo) is honoured without any prompt.
	yolo := newAnsweringPermissions(t, func(p permission.Service, req permission.PermissionRequest) { p.Deny(req) })
	yolo.SetGlobalAutoApprove(true)
	wake = &scheduleWakeupTool{cronBase{svc: get, permissions: yolo}}
	if r := runTool(t, wake, cronCtx("s1"), `{"delay_seconds":120,"prompt":"x"}`); r.IsError {
		t.Fatalf("auto-approved wakeup failed: %s", r.Content)
	}
	if len(yolo.Published()) != 0 {
		t.Fatal("auto-approve must not prompt")
	}
}

func TestCronToolsInheritChainFromContext(t *testing.T) {
	svc := cronTestSvc()
	create := &cronCreateTool{cronBase{svc: func() *sessioncron.Service { return svc }}}
	root := time.Now().Add(2 * time.Hour)

	ctx := sessioncron.WithChain(cronCtx("s1"), sessioncron.Chain{Depth: 2, RootExpiresAt: root})
	if r := runTool(t, create, ctx, `{"cron":"*/5 * * * *","prompt":"x"}`); r.IsError {
		t.Fatal(r.Content)
	}
	j := svc.List("s1")[0]
	if j.ChainDepth != 3 || !j.ExpiresAt.Equal(root) {
		t.Fatalf("job must inherit depth+1 and the root expiry: %+v", j)
	}

	tooDeep := sessioncron.WithChain(cronCtx("s1"), sessioncron.Chain{Depth: sessioncron.MaxChainDepth, RootExpiresAt: root})
	if r := runTool(t, create, tooDeep, `{"cron":"*/5 * * * *","prompt":"x"}`); !r.IsError || !strings.Contains(r.Content, "in a row") {
		t.Fatalf("chain over the limit must be rejected clearly: %+v", r)
	}
}
