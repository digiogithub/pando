package runtime

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/digiogithub/pando/internal/config"
)

// fakeDockerAPI is a minimal in-process Docker Engine API used to exercise
// dockerRuntime without a real daemon. It records the requests it receives.
type fakeDockerAPI struct {
	t *testing.T

	mu           sync.Mutex
	localImages  []string
	calls        []string
	createName   string
	createBody   map[string]any
	execBody     map[string]any
	killSignal   string
	removeStatus int // status for DELETE /containers/cid-new (0 = 204)
}

var apiVersionPrefix = regexp.MustCompile(`^/v[0-9.]+`)

func (f *fakeDockerAPI) record(call string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
}

func (f *fakeDockerAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := apiVersionPrefix.ReplaceAllString(r.URL.Path, "")
	if path != "/_ping" {
		f.record(r.Method + " " + path)
	}

	writeJSON := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	decode := func() map[string]any {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			f.t.Errorf("decode %s body: %v", path, err)
		}
		return body
	}

	switch {
	case path == "/_ping":
		w.Header().Set("Api-Version", "1.47")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "OK")
	case r.Method == http.MethodGet && path == "/images/json":
		var items []map[string]any
		for _, tag := range f.localImages {
			items = append(items, map[string]any{"Id": "sha256:" + tag, "RepoTags": []string{tag}})
		}
		if items == nil {
			items = []map[string]any{}
		}
		writeJSON(http.StatusOK, items)
	case r.Method == http.MethodPost && path == "/images/create":
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"status":"Pulling from library/alpine"}`+"\n"+`{"status":"Download complete"}`+"\n")
	case r.Method == http.MethodGet && path == "/containers/json":
		writeJSON(http.StatusOK, []map[string]any{
			{"Id": "cid-old", "Names": []string{"/pando-docker-sess-1"}},
			{"Id": "cid-other", "Names": []string{"/unrelated"}},
		})
	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/containers/"):
		if path == "/containers/cid-new" && f.removeStatus != 0 {
			writeJSON(f.removeStatus, map[string]string{"message": "No such container: cid-new"})
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPost && path == "/containers/create":
		f.mu.Lock()
		f.createName = r.URL.Query().Get("name")
		f.mu.Unlock()
		body := decode()
		f.mu.Lock()
		f.createBody = body
		f.mu.Unlock()
		writeJSON(http.StatusCreated, map[string]any{"Id": "cid-new", "Warnings": []string{}})
	case r.Method == http.MethodPost && (path == "/containers/cid-new/start" || path == "/containers/cid-new/stop"):
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPost && path == "/containers/cid-new/kill":
		f.mu.Lock()
		f.killSignal = r.URL.Query().Get("signal")
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPost && path == "/containers/cid-new/exec":
		body := decode()
		f.mu.Lock()
		f.execBody = body
		f.mu.Unlock()
		writeJSON(http.StatusCreated, map[string]string{"Id": "exec-1"})
	case r.Method == http.MethodPost && path == "/exec/exec-1/start":
		// Drain the request body first: closing a hijacked connection with
		// unread input makes the kernel send RST instead of FIN.
		_, _ = io.Copy(io.Discard, r.Body)
		hj, ok := w.(http.Hijacker)
		if !ok {
			f.t.Fatalf("response writer cannot hijack")
		}
		conn, buf, err := hj.Hijack()
		if err != nil {
			f.t.Errorf("hijack: %v", err)
			return
		}
		defer conn.Close()
		_, _ = buf.WriteString("HTTP/1.1 101 UPGRADED\r\n" +
			"Content-Type: application/vnd.docker.multiplexed-stream\r\n" +
			"Connection: Upgrade\r\nUpgrade: tcp\r\n\r\n")
		writeFrame(buf, 1, "hello stdout\n")
		writeFrame(buf, 2, "oops stderr\n")
		_ = buf.Flush()
	case r.Method == http.MethodGet && path == "/exec/exec-1/json":
		writeJSON(http.StatusOK, map[string]any{"ID": "exec-1", "ContainerID": "cid-new", "Running": false, "ExitCode": 3})
	default:
		f.t.Errorf("unexpected docker API call %s %s", r.Method, r.URL.Path)
		writeJSON(http.StatusNotFound, map[string]string{"message": "not found"})
	}
}

// writeFrame writes one stdcopy-multiplexed frame (stream 1=stdout, 2=stderr).
func writeFrame(w io.Writer, stream byte, payload string) {
	header := make([]byte, 8)
	header[0] = stream
	binary.BigEndian.PutUint32(header[4:], uint32(len(payload)))
	_, _ = w.Write(header)
	_, _ = io.WriteString(w, payload)
}

func newFakeDockerRuntime(t *testing.T, cfg config.ContainerConfig) (*dockerRuntime, *fakeDockerAPI) {
	t.Helper()
	fake := &fakeDockerAPI{t: t}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)

	cfg.Socket = "tcp://" + strings.TrimPrefix(srv.URL, "http://")
	rt, err := NewDockerRuntime(cfg)
	if err != nil {
		t.Fatalf("NewDockerRuntime: %v", err)
	}
	return rt.(*dockerRuntime), fake
}

func TestDockerRuntimeLifecycleAgainstFakeAPI(t *testing.T) {
	ctx := context.Background()
	rt, fake := newFakeDockerRuntime(t, config.ContainerConfig{
		Image:           "alpine:3.20",
		WorkDir:         "/workspace",
		CPULimit:        "1.5",
		PidsLimit:       64,
		NoNewPrivileges: true,
		ExtraEnv:        []string{"FOO=bar"},
	})

	if err := rt.StartSession(ctx, "sess-1", "/host/project"); err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	if got := rt.sessionContainerID("sess-1"); got != "cid-new" {
		t.Fatalf("container id = %q, want cid-new", got)
	}

	fake.mu.Lock()
	if fake.createName != "pando-docker-sess-1" {
		t.Errorf("create name = %q", fake.createName)
	}
	if fake.createBody["Image"] != "alpine:3.20" || fake.createBody["WorkingDir"] != "/workspace" {
		t.Errorf("create config = %v", fake.createBody)
	}
	hostCfg, _ := fake.createBody["HostConfig"].(map[string]any)
	if hostCfg == nil {
		t.Fatalf("missing HostConfig in create body: %v", fake.createBody)
	}
	binds, _ := hostCfg["Binds"].([]any)
	if len(binds) == 0 || binds[0] != "/host/project:/workspace" {
		t.Errorf("binds = %v", binds)
	}
	if hostCfg["NetworkMode"] != "none" {
		t.Errorf("network mode = %v", hostCfg["NetworkMode"])
	}
	if hostCfg["NanoCpus"] != float64(1_500_000_000) || hostCfg["PidsLimit"] != float64(64) {
		t.Errorf("resources = NanoCpus:%v PidsLimit:%v", hostCfg["NanoCpus"], hostCfg["PidsLimit"])
	}
	if rp, _ := hostCfg["RestartPolicy"].(map[string]any); rp["Name"] != "no" {
		t.Errorf("restart policy = %v", hostCfg["RestartPolicy"])
	}
	if so, _ := hostCfg["SecurityOpt"].([]any); len(so) != 1 || so[0] != "no-new-privileges" {
		t.Errorf("security opts = %v", hostCfg["SecurityOpt"])
	}
	fake.mu.Unlock()

	res, err := rt.Exec(ctx, "sess-1", "echo hi", []string{"EXTRA=1"})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if res.Stdout != "hello stdout\n" || res.Stderr != "oops stderr\n" || res.ExitCode != 3 {
		t.Fatalf("exec result = %+v", res)
	}
	fake.mu.Lock()
	if cmd, _ := fake.execBody["Cmd"].([]any); len(cmd) != 3 || cmd[2] != "echo hi" {
		t.Errorf("exec cmd = %v", fake.execBody["Cmd"])
	}
	if env, _ := fake.execBody["Env"].([]any); len(env) != 2 || env[0] != "FOO=bar" || env[1] != "EXTRA=1" {
		t.Errorf("exec env = %v", fake.execBody["Env"])
	}
	fake.mu.Unlock()
	if out, err := rt.Output(ctx, "sess-1"); err != nil || !strings.Contains(out, "hello stdout") {
		t.Errorf("Output = %q, %v", out, err)
	}

	if err := rt.Kill(ctx, "sess-1"); err != nil {
		t.Fatalf("Kill: %v", err)
	}
	fake.mu.Lock()
	if fake.killSignal != "SIGKILL" {
		t.Errorf("kill signal = %q", fake.killSignal)
	}
	// A 404 on remove must be tolerated by StopSession.
	fake.removeStatus = http.StatusNotFound
	fake.mu.Unlock()

	if err := rt.StopSession(ctx, "sess-1"); err != nil {
		t.Fatalf("StopSession: %v", err)
	}
	if _, ok := rt.getSession("sess-1"); ok {
		t.Fatal("session still registered after StopSession")
	}

	fake.mu.Lock()
	calls := strings.Join(fake.calls, "\n")
	fake.mu.Unlock()
	for _, want := range []string{
		"GET /images/json",
		"POST /images/create", // image missing locally -> if-not-present pulls
		"GET /containers/json",
		"DELETE /containers/cid-old", // stale container with the same name removed
		"POST /containers/create",
		"POST /containers/cid-new/start",
		"POST /containers/cid-new/exec",
		"POST /exec/exec-1/start",
		"GET /exec/exec-1/json",
		"POST /containers/cid-new/kill",
		"POST /containers/cid-new/stop",
		"DELETE /containers/cid-new",
	} {
		if !strings.Contains(calls, want) {
			t.Errorf("missing call %q in:\n%s", want, calls)
		}
	}
	if strings.Contains(calls, "cid-other") {
		t.Errorf("unrelated container touched:\n%s", calls)
	}
}

func TestDockerRuntimePullPolicies(t *testing.T) {
	ctx := context.Background()

	t.Run("present image is not pulled", func(t *testing.T) {
		rt, fake := newFakeDockerRuntime(t, config.ContainerConfig{Image: "alpine:3.20"})
		fake.localImages = []string{"alpine:3.20"}
		if err := rt.ensureImage(ctx, "s"); err != nil {
			t.Fatalf("ensureImage: %v", err)
		}
		if strings.Contains(strings.Join(fake.calls, "\n"), "/images/create") {
			t.Errorf("unexpected pull: %v", fake.calls)
		}
	})

	t.Run("never fails when missing", func(t *testing.T) {
		rt, _ := newFakeDockerRuntime(t, config.ContainerConfig{Image: "alpine:3.20", PullPolicy: "never"})
		if err := rt.ensureImage(ctx, "s"); err == nil || !strings.Contains(err.Error(), "pull_policy=never") {
			t.Fatalf("ensureImage err = %v", err)
		}
	})

	t.Run("always pulls", func(t *testing.T) {
		rt, fake := newFakeDockerRuntime(t, config.ContainerConfig{Image: "alpine:3.20", PullPolicy: "always"})
		fake.localImages = []string{"alpine:3.20"}
		if err := rt.ensureImage(ctx, "s"); err != nil {
			t.Fatalf("ensureImage: %v", err)
		}
		if !strings.Contains(strings.Join(fake.calls, "\n"), "POST /images/create") {
			t.Errorf("expected pull: %v", fake.calls)
		}
	})
}

func TestNormalizeDockerHost(t *testing.T) {
	cases := map[string]string{
		"/var/run/docker.sock": "unix:///var/run/docker.sock",
		"tcp://127.0.0.1:2375": "tcp://127.0.0.1:2375",
		"run/docker.sock":      "unix://run/docker.sock",
		"unix:///tmp/d.sock":   "unix:///tmp/d.sock",
	}
	for in, want := range cases {
		if got := normalizeDockerHost(in); got != want {
			t.Errorf("normalizeDockerHost(%q) = %q, want %q", in, got, want)
		}
	}
}
