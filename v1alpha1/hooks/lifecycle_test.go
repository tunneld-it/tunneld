package hooks

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	v1 "github.com/tunnel-pizza/tunneld/v1"
)

// script puts an executable sh script named name in dir.
func script(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// post posts hook to s's lifecycle path, answering its status and body.
func post(t *testing.T, s served, hook, body string) (int, string) {
	t.Helper()
	return postCtx(t, t.Context(), s, hook, body)
}

func postCtx(t *testing.T, ctx context.Context, s served, hook, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(s.base, "/_tunneld")+LifecyclePaths["aws.microvm"]+hook, strings.NewReader(body))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

// needsSh skips a test whose scripts are sh.
func needsSh(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the scripts are sh")
	}
}

// TestUpperSnake pins how a field's or a hook's name becomes a variable's.
func TestUpperSnake(t *testing.T) {
	for in, want := range map[string]string{
		"microvmId": "MICROVM_ID", "runHookPayload": "RUN_HOOK_PAYLOAD", "URLPath": "URL_PATH",
		"apiRequestID": "API_REQUEST_ID", "v2Name": "V2_NAME", "snap-shot": "SNAP_SHOT", "a_b": "A_B",
		"suspend": "SUSPEND", "X": "X", "": "", "a.b": "", "café": "", "a b": "",
	} {
		if got, _ := upperSnake(in); got != want {
			t.Errorf("upperSnake(%q) = %q, want %q", in, got, want)
		}
	}
	if got := TimeoutEnv("snap-shot"); got != "TUNNELD_HOOKS_SNAP_SHOT_TIMEOUT" {
		t.Errorf("TimeoutEnv(snap-shot) = %q", got)
	}
}

// TestHookEnviron pins a script's environment: tunneld's without its secrets,
// the hooks' address or any TUNNELD_HOOK* of its own; TUNNELD_HOOK; and each
// string field of a JSON object body as TUNNELD_HOOK_<FIELD>, never one that
// isn't a string, won't convert, or holds a NUL.
func TestHookEnviron(t *testing.T) {
	t.Setenv(v1.WWWAuthenticateEnv, "secret")
	t.Setenv(v1.HooksAddrEnv, ":32768")
	t.Setenv("TUNNELD_HOOK_STALE", "1")
	t.Setenv(v1.HooksDirEnv, "/etc/tunneld/hooks.d")
	mine := func(env []string) map[string]string {
		got := map[string]string{}
		for _, kv := range env {
			if name, value, _ := strings.Cut(kv, "="); strings.HasPrefix(name, "TUNNELD_") {
				got[name] = value
			}
		}
		return got
	}
	got := mine(hookEnviron("run", []byte(`{"microvmId":"mvm-1","runHookPayload":"t=1","n":3,"ok":true,"o":{},"a.b":"x","nul":"a\u0000b"}`)))
	want := map[string]string{"TUNNELD_HOOK": "run", "TUNNELD_HOOK_MICROVM_ID": "mvm-1", "TUNNELD_HOOK_RUN_HOOK_PAYLOAD": "t=1", v1.HooksDirEnv: "/etc/tunneld/hooks.d"}
	if len(got) != len(want) {
		t.Errorf("run's environment = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("run's %s = %q, want %q (all: %v)", k, got[k], v, got)
		}
	}
	for _, body := range []string{"", "not json", `["a"]`, `"s"`, "null"} {
		if got := mine(hookEnviron("suspend", []byte(body))); len(got) != 2 || got["TUNNELD_HOOK"] != "suspend" {
			t.Errorf("suspend with body %q = %v, want TUNNELD_HOOK alone beside the directory", body, got)
		}
	}
}

// TestTimeouts pins the timeout variables: whole seconds or a duration, held
// to the hook's ceiling with a warning, refused before anything listens when
// under 5 s or no duration at all, a dashed hook's taken, and an option over
// its variable.
func TestTimeouts(t *testing.T) {
	var logged bytes.Buffer
	t.Setenv("TUNNELD_HOOKS_SUSPEND_TIMEOUT", "25")
	t.Setenv("TUNNELD_HOOKS_READY_TIMEOUT", "1m30s")
	t.Setenv("TUNNELD_HOOKS_RESUME_TIMEOUT", "100")
	t.Setenv("TUNNELD_HOOKS_SNAP_SHOT_TIMEOUT", "7")
	t.Setenv("TUNNELD_HOOKS_RUN_TIMEOUT", "9")
	s := serve(t, WithLog(slog.New(slog.NewTextHandler(&logged, nil))), WithTimeout("run", time.Second))
	for hook, want := range map[string]time.Duration{
		"suspend": 25 * time.Second, "ready": 90 * time.Second, "resume": 60 * time.Second,
		"snap-shot": 7 * time.Second, "run": time.Second, "terminate": 60 * time.Second, "validate": time.Hour,
	} {
		if got := s.h.limit(hook); got != want {
			t.Errorf("limit(%s) = %v, want %v", hook, got, want)
		}
	}
	if !strings.Contains(logged.String(), "TUNNELD_HOOKS_RESUME_TIMEOUT") {
		t.Errorf("no warning for a timeout past the ceiling: %q", logged.String())
	}

	for _, bad := range []string{"4", "0", "-1", "4s", "abc", ""} {
		t.Run(bad, func(t *testing.T) {
			t.Setenv("TUNNELD_HOOKS_SUSPEND_TIMEOUT", bad)
			_, err := New(WithDir(t.TempDir())).Serve(t.Context(), "127.0.0.1:0")
			if !errors.Is(err, v1.ErrInvalidEnv) || !strings.Contains(err.Error(), "TUNNELD_HOOKS_SUSPEND_TIMEOUT") {
				t.Errorf("Serve with %q = %v, want ErrInvalidEnv naming the variable", bad, err)
			}
		})
	}
}

// TestLifecycleRequests pins what reaches the scripts: a POST of a hook
// named as hooks are named, any such name, one added later included; a
// GET a 405, a name that isn't one a 404, a body over the limit a 413 with
// nothing run; no directory, or an empty one, a 200.
func TestLifecycleRequests(t *testing.T) {
	needsSh(t)
	dir := t.TempDir()
	ran := filepath.Join(t.TempDir(), "ran")
	s := serve(t, WithHooksDir(filepath.Join(dir, "missing")))
	if code, body := post(t, s, "suspend", ""); code != 200 {
		t.Errorf("no directory = %d %q, want 200", code, body)
	}
	s = serve(t, WithHooksDir(dir))
	if code, body := post(t, s, "suspend", ""); code != 200 {
		t.Errorf("an empty directory = %d %q, want 200", code, body)
	}
	script(t, dir, "10-ran", `echo "$1" >> `+ran)
	if code, _ := post(t, s, "snapshot", ""); code != 200 {
		t.Errorf("a new hook's name = %d, want it run", code)
	}
	res, err := http.Get(strings.TrimSuffix(s.base, "/_tunneld") + LifecyclePaths["aws.microvm"] + "suspend")
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != 405 || res.Header.Get("Allow") != "POST" {
		t.Errorf("GET = %d, Allow %q; want 405, POST", res.StatusCode, res.Header.Get("Allow"))
	}
	for _, name := range []string{"Suspend", "a_b", "-x", "9x", "a/b", "%2e%2e"} {
		if code, _ := post(t, s, name, ""); code != 404 {
			t.Errorf("hook %q = %d, want 404", name, code)
		}
	}
	maxBody = 8
	t.Cleanup(func() { maxBody = 1 << 20 })
	if code, _ := post(t, s, "run", `{"microvmId":"mvm-1"}`); code != 413 {
		t.Errorf("a body over the limit = %d, want 413", code)
	}
	if b, _ := os.ReadFile(ran); string(b) != "snapshot\n" {
		t.Errorf("ran = %q, want snapshot alone: nothing for a refused request", b)
	}
}

// TestLifecycleScripts pins which scripts run and how: executable regular
// files, links to them followed, named as run-parts takes them, in byte-wise
// order, the directory read again for every hook; each as <script> <hook>
// from /, its own copy of the body on stdin, its output on the records'
// stream behind its name and the hook.
func TestLifecycleScripts(t *testing.T) {
	needsSh(t)
	dir, out := t.TempDir(), t.TempDir()
	log := filepath.Join(out, "log")
	s := serve(t, WithHooksDir(dir))
	each := `printf '%s %s %s %s ' "$(basename "$0")" "$1" "$TUNNELD_HOOK" "$PWD" >> ` + log + `; cat >> ` + log + `; echo >> ` + log
	script(t, dir, "20-b", each+"; echo said-b; printf partial")
	script(t, dir, "10-a", each+"; echo said-a >&2")
	script(t, dir, "Z9", each)
	_ = os.Symlink(filepath.Join(dir, "10-a"), filepath.Join(dir, "15-link"))
	for _, skipped := range []string{"README.md", ".hidden", "30-c.bak", "40-d.dpkg-old"} {
		script(t, dir, skipped, `echo ran >> `+log)
	}
	_ = os.WriteFile(filepath.Join(dir, "50-not-exec"), []byte("#!/bin/sh\necho ran >> "+log+"\n"), 0o644)
	_ = os.Mkdir(filepath.Join(dir, "60-dir"), 0o755)

	if code, body := post(t, s, "suspend", "BODY"); code != 200 {
		t.Fatalf("suspend = %d %q", code, body)
	}
	b, _ := os.ReadFile(log)
	want := "10-a suspend suspend / BODY\n15-link suspend suspend / BODY\n20-b suspend suspend / BODY\nZ9 suspend suspend / BODY\n"
	if string(b) != want {
		t.Errorf("ran:\n%s\nwant:\n%s", b, want)
	}
	for _, line := range []string{"hooks.d/10-a suspend: said-a\n", "hooks.d/20-b suspend: said-b\n", "hooks.d/20-b suspend: partial\n"} {
		if !strings.Contains(s.logged.String(), line) {
			t.Errorf("logged %q, want %q", s.logged.String(), line)
		}
	}

	_ = os.Remove(filepath.Join(dir, "Z9"))
	script(t, dir, "05-new", each)
	_ = os.Remove(log)
	_, _ = post(t, s, "resume", "")
	if b, _ := os.ReadFile(log); !strings.HasPrefix(string(b), "05-new resume") || strings.Contains(string(b), "Z9") {
		t.Errorf("after changing the directory, ran:\n%s\nwant 05-new first and no Z9", b)
	}
}

// TestLifecycleAnswers pins the answer: the first failure stops the hook, a
// 500 naming it, its status and its stderr's end; exit 75 a 503; a script a
// signal ended 128 plus the signal; terminate running every script anyway
// and naming its first failure.
func TestLifecycleAnswers(t *testing.T) {
	needsSh(t)
	dir, out := t.TempDir(), t.TempDir()
	log := filepath.Join(out, "log")
	s := serve(t, WithHooksDir(dir))
	script(t, dir, "10-fail", `echo "10 $1" >> `+log+`; echo "flush failed" >&2; [ "$1" = suspend ] && exit 3; [ "$1" = ready ] && exit 75; [ "$1" = run ] && kill -TERM $$; exit 0`)
	script(t, dir, "20-after", `echo "20 $1" >> `+log+`; [ "$1" = terminate ] && exit 4; exit 0`)

	code, body := post(t, s, "suspend", "")
	if code != 500 || !strings.Contains(body, "hooks.d/10-fail suspend: exit status 3") || !strings.Contains(body, "flush failed") {
		t.Errorf("a failure = %d %q, want 500 naming it with its stderr", code, body)
	}
	if code, body := post(t, s, "ready", ""); code != 503 || !strings.Contains(body, "10-fail ready: not yet") {
		t.Errorf("exit 75 = %d %q, want 503", code, body)
	}
	if code, body := post(t, s, "run", ""); code != 500 || !strings.Contains(body, "exit status "+strconv.Itoa(128+int(syscall.SIGTERM))) {
		t.Errorf("a signalled script = %d %q, want 500 with 128 plus the signal", code, body)
	}
	code, body = post(t, s, "terminate", "")
	if code != 500 || !strings.Contains(body, "20-after terminate: exit status 4") {
		t.Errorf("terminate = %d %q, want 500 naming 20-after", code, body)
	}
	if b, _ := os.ReadFile(log); string(b) != "10 suspend\n10 ready\n10 run\n10 terminate\n20 terminate\n" {
		t.Errorf("ran:\n%s\nwant the scripts after a failure skipped, but on terminate", b)
	}
	script(t, dir, "05-fail", `echo "05 $1" >> `+log+`; exit 2`)
	_ = os.Remove(log)
	if code, body := post(t, s, "terminate", ""); code != 500 || !strings.Contains(body, "05-fail terminate: exit status 2") {
		t.Errorf("terminate = %d %q, want its first failure named", code, body)
	}
	if b, _ := os.ReadFile(log); string(b) != "05 terminate\n10 terminate\n20 terminate\n" {
		t.Errorf("terminate ran:\n%s\nwant every script", b)
	}
}

// TestLifecycleTime pins a hook's time: its limit ends the running script,
// SIGTERM within the grace of it, or halfway for a limit under two graces,
// and SIGKILL at it, and the scripts after
// it never run, answered at the limit, 503 on ready and 500 elsewhere; a
// request that closes ends its script's session; a hook waits for the one
// before it.
func TestLifecycleTime(t *testing.T) {
	needsSh(t)
	dir, out := t.TempDir(), t.TempDir()
	log := filepath.Join(out, "log")
	runCeiling, buildCeiling = 2*time.Second, 2*time.Second
	t.Cleanup(func() { runCeiling, buildCeiling = 60*time.Second, 3600*time.Second })
	s := serve(t, WithHooksDir(dir), WithTimeout("suspend", 1200*time.Millisecond), WithTimeout("brief", time.Second))
	s.h.grace = 800 * time.Millisecond
	script(t, dir, "10-slow", `trap 'echo "term $1" >> `+log+`; exit 9' TERM
[ "$1" = stubborn ] && trap '' TERM
echo $$ > `+filepath.Join(out, "pid")+`
sleep 30 & echo $! > `+filepath.Join(out, "child")+`
wait; while :; do sleep 0.1; done`)
	script(t, dir, "20-after", `echo "after $1" >> `+log)

	for _, want := range []struct {
		hook  string
		code  int
		limit time.Duration
	}{
		{"suspend", 500, 1200 * time.Millisecond}, {"brief", 500, time.Second}, {"ready", 503, 2 * time.Second}, {"stubborn", 500, 2 * time.Second},
	} {
		hook := want.hook
		start := time.Now()
		code, body := post(t, s, hook, "")
		took := time.Since(start)
		if code != want.code || !strings.Contains(body, "10-slow "+hook+": out of time, its limit "+want.limit.String()) {
			t.Errorf("%s = %d %q, want %d out of time at %v", hook, code, body, want.code, want.limit)
		}
		// A script that heeds SIGTERM ends a grace before the limit; one that
		// ignores it, at the limit.
		grace := min(s.h.grace, want.limit/2)
		lo, hi := want.limit-grace, want.limit-grace/2
		if hook == "stubborn" {
			lo, hi = want.limit-50*time.Millisecond, want.limit+s.h.grace/2
		}
		if took < lo || took > hi {
			t.Errorf("%s answered after %v, want between %v and %v", hook, took, lo, hi)
		}
		pid, _ := os.ReadFile(filepath.Join(out, "pid"))
		if n, _ := strconv.Atoi(strings.TrimSpace(string(pid))); n == 0 || alive(n) {
			t.Errorf("%s: its script, %q, still runs", hook, pid)
		}
		child, _ := os.ReadFile(filepath.Join(out, "child"))
		if n, _ := strconv.Atoi(strings.TrimSpace(string(child))); n == 0 || alive(n) {
			t.Errorf("%s: the child its script started, %q, still runs", hook, child)
		}
	}
	b, _ := os.ReadFile(log)
	if string(b) != "term suspend\nterm brief\nterm ready\n" {
		t.Errorf("logged:\n%s\nwant SIGTERM heard but by the one ignoring it, and nothing after the slow script", b)
	}

	_ = os.Remove(filepath.Join(out, "pid"))
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		for !exists(filepath.Join(out, "pid")) {
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
	}()
	if code, _ := postCtx(t, ctx, s, "resume", ""); code != 0 {
		t.Errorf("a request that closed was answered %d", code)
	}
	pid, _ := os.ReadFile(filepath.Join(out, "pid"))
	n, _ := strconv.Atoi(strings.TrimSpace(string(pid)))
	for deadline := time.Now().Add(2 * time.Second); alive(n) && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
	}
	if n == 0 || alive(n) {
		t.Errorf("a closed request's script, %q, still runs", pid)
	}
	if !strings.Contains(s.logged.String(), "hooks.d/10-slow resume: request closed") {
		t.Errorf("logged %q, want the closed request said", s.logged.String())
	}

	_ = os.Remove(filepath.Join(dir, "10-slow"))
	script(t, dir, "20-after", `echo "start $1" >> `+log+`; sleep 0.3; echo "end $1" >> `+log)
	_ = os.Remove(log)
	var wg sync.WaitGroup
	for _, hook := range []string{"one", "two"} {
		wg.Go(func() { post(t, s, hook, "") })
		time.Sleep(50 * time.Millisecond)
	}
	wg.Wait()
	if b, _ := os.ReadFile(log); string(b) != "start one\nend one\nstart two\nend two\n" {
		t.Errorf("two hooks at once ran:\n%s\nwant one after the other", b)
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// alive is whether process pid is still there.
func alive(pid int) bool {
	p, err := os.FindProcess(pid)
	return err == nil && p.Signal(syscall.Signal(0)) == nil
}

// TestLifecyclePaths pins where the hooks are posted: every provider's path
// in LifecyclePaths, one added to it included, and beside them each from
// TUNNELD_HOOKS_PATHS and WithLifecyclePaths, a trailing slash or none, every
// one answered alike; anything else on the listener a 404. A path that isn't
// a clean absolute one, or is tunneld's own, is refused before anything
// listens.
func TestLifecyclePaths(t *testing.T) {
	needsSh(t)
	dir := t.TempDir()
	ran := filepath.Join(t.TempDir(), "ran")
	script(t, dir, "10-ran", `echo "$1" >> `+ran)
	t.Setenv(PathsEnv, " /other/runtime/v2 , /third/hooks/,")
	s := serve(t, WithHooksDir(dir), WithLifecyclePaths("/code/v1"))
	root := strings.TrimSuffix(s.base, "/_tunneld")
	for path, want := range map[string]int{
		LifecyclePaths["aws.microvm"] + "suspend": 200, "/other/runtime/v2/resume": 200, "/third/hooks/run": 200, "/code/v1/ready": 200,
		"/other/runtime/suspend": 404, "/elsewhere/v1/suspend": 404,
	} {
		res, err := http.Post(root+path, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != want {
			t.Errorf("POST %s = %d, want %d", path, res.StatusCode, want)
		}
	}
	if b, _ := os.ReadFile(ran); len(strings.Fields(string(b))) != 4 {
		t.Errorf("ran %q, want the four hooks", b)
	}

	for _, bad := range []string{"relative/v1", "/a b/", "/a/../b", "/x//y", "/{hook}/", "/_tunneld/hooks/", "/a,b"} {
		t.Run(bad, func(t *testing.T) {
			t.Setenv(PathsEnv, bad)
			_, err := New(WithDir(t.TempDir())).Serve(t.Context(), "127.0.0.1:0")
			if !errors.Is(err, v1.ErrInvalidEnv) || !strings.Contains(err.Error(), PathsEnv) {
				t.Errorf("Serve with %q = %v, want ErrInvalidEnv naming %s", bad, err, PathsEnv)
			}
		})
	}
	t.Setenv(PathsEnv, "")
	if _, err := New(WithDir(t.TempDir()), WithLifecyclePaths("nope")).Serve(t.Context(), "127.0.0.1:0"); err == nil {
		t.Error("Serve with a lifecycle path that isn't one = nil, want it refused")
	}

	LifecyclePaths["other.vm"] = "/other/vm/v1"
	t.Cleanup(func() { delete(LifecyclePaths, "other.vm") })
	s = serve(t, WithHooksDir(dir))
	root = strings.TrimSuffix(s.base, "/_tunneld")
	for _, path := range []string{LifecyclePaths["aws.microvm"] + "run", "/other/vm/v1/run"} {
		if res, err := http.Post(root+path, "", nil); err != nil || res.StatusCode != 200 {
			t.Errorf("POST %s with a provider added to LifecyclePaths = %v, %v; want 200", path, res, err)
		} else {
			_ = res.Body.Close()
		}
	}
}
