package hooks

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net"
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
	"github.com/tunnel-pizza/tunneld/v1alpha1/util/envutil"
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

// TestHookEnviron pins a script's environment: tunneld's without its secrets
// or any TUNNELD_HOOK* of its own, with the hooks' address; TUNNELD_HOOK; and each
// string field of a JSON object body as TUNNELD_HOOK_<FIELD>, never one that
// isn't a string, won't convert, holds a NUL, or is longer than the
// environment takes, which it names.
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
	env, dropped := hookEnviron("run", []byte(`{"microvmId":"mvm-1","runHookPayload":"t=1","n":3,"ok":true,"o":{},"a.b":"x","nul":"a\u0000b","big":"`+strings.Repeat("x", maxField+1)+`"}`))
	got := mine(env)
	if len(dropped) != 1 || dropped[0] != "big" {
		t.Errorf("dropped = %v, want big, too long for the environment", dropped)
	}
	want := map[string]string{"TUNNELD_HOOK": "run", "TUNNELD_HOOK_MICROVM_ID": "mvm-1", "TUNNELD_HOOK_RUN_HOOK_PAYLOAD": "t=1", v1.HooksDirEnv: "/etc/tunneld/hooks.d", v1.HooksAddrEnv: ":32768"}
	if len(got) != len(want) {
		t.Errorf("run's environment = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("run's %s = %q, want %q (all: %v)", k, got[k], v, got)
		}
	}
	for _, body := range []string{"", "not json", `["a"]`, `"s"`, "null"} {
		if env, _ := hookEnviron("suspend", []byte(body)); len(mine(env)) != 3 || mine(env)["TUNNELD_HOOK"] != "suspend" {
			t.Errorf("suspend with body %q = %v, want TUNNELD_HOOK alone beside the directory and the address", body, mine(env))
		}
	}
	if strings.Contains(strings.Join(envutil.Environ(), "\n"), v1.HooksAddrEnv+"=") {
		t.Errorf("a program tunneld starts sees %s, want it kept from it", v1.HooksAddrEnv)
	}

	// The record a run payload set, hidden from every other program, reaches
	// a script; another payload name stays hidden from it too.
	t.Setenv("LIBTUNNEL__CLOUDFLARE_RECORD_ID", "rec-1")
	t.Setenv("LIBTUNNEL__TEST_OTHER", "x")
	envutil.Hide("LIBTUNNEL__CLOUDFLARE_RECORD_ID", "LIBTUNNEL__TEST_OTHER")
	env, _ = hookEnviron("run", nil)
	script := strings.Join(env, "\n")
	if !strings.Contains(script, "LIBTUNNEL__CLOUDFLARE_RECORD_ID=rec-1") || strings.Contains(script, "LIBTUNNEL__TEST_OTHER=") {
		t.Errorf("a script's environment = %q, want the record and not the other payload name", script)
	}
	if strings.Count(script, "LIBTUNNEL__CLOUDFLARE_RECORD_ID=") != 1 {
		t.Errorf("the record appears %d times, want once", strings.Count(script, "LIBTUNNEL__CLOUDFLARE_RECORD_ID="))
	}
	if strings.Contains(strings.Join(envutil.Environ(), "\n"), "LIBTUNNEL__CLOUDFLARE_RECORD_ID=") {
		t.Error("a program tunneld starts sees the record, want it kept from it")
	}
}

// TestScriptsSeeTheHooksAddr pins a script reaching the hooks' listener: it
// sees v1.HooksAddrEnv as tunneld got it.
func TestScriptsSeeTheHooksAddr(t *testing.T) {
	needsSh(t)
	dir, out := t.TempDir(), filepath.Join(t.TempDir(), "addr")
	script(t, dir, "50-addr", `printf '%s' "$TUNNELD_HOOKS_ADDR" > `+out)
	s := serve(t, WithHooksDir(dir))
	t.Setenv(v1.HooksAddrEnv, "0.0.0.0:32768")
	if code, body := post(t, s, "ready", ""); code != http.StatusOK {
		t.Fatalf("ready = %d %q", code, body)
	}
	if got, _ := os.ReadFile(out); string(got) != "0.0.0.0:32768" {
		t.Errorf("the script saw %s = %q, want 0.0.0.0:32768", v1.HooksAddrEnv, got)
	}
}

// TestScriptsLeaveOutTheQuicWarning pins a script not seeing
// envutil.QuicWarningEnv when it was set after tunneld started, as libtunnel
// sets it.
func TestScriptsLeaveOutTheQuicWarning(t *testing.T) {
	needsSh(t)
	if _, set := os.LookupEnv(envutil.QuicWarningEnv); set {
		t.Skipf("%s was set when this test started", envutil.QuicWarningEnv)
	}
	t.Setenv(envutil.QuicWarningEnv, "true")
	dir, out := t.TempDir(), filepath.Join(t.TempDir(), "quic")
	script(t, dir, "50-quic", `printf '%s' "${`+envutil.QuicWarningEnv+`-unset}" > `+out)
	s := serve(t, WithHooksDir(dir))
	if code, body := post(t, s, "ready", ""); code != http.StatusOK {
		t.Fatalf("ready = %d %q", code, body)
	}
	if got, _ := os.ReadFile(out); string(got) != "unset" {
		t.Errorf("the script saw %s = %q, want it unset", envutil.QuicWarningEnv, got)
	}
}

// TestTimeouts pins the timeout variables: whole seconds or a duration, held
// to the hook's ceiling with a warning, refused before anything listens when
// under a second or no duration at all, a dashed hook's taken, and a
// variable over its option, an option alone taken; and the hooks.d variable
// over its option too.
func TestTimeouts(t *testing.T) {
	var logged bytes.Buffer
	t.Setenv("TUNNELD_HOOKS_SUSPEND_TIMEOUT", "25")
	t.Setenv("TUNNELD_HOOKS_READY_TIMEOUT", "1m30s")
	t.Setenv("TUNNELD_HOOKS_RESUME_TIMEOUT", "100")
	t.Setenv("TUNNELD_HOOKS_SNAP_SHOT_TIMEOUT", "7")
	t.Setenv("TUNNELD_HOOKS_RUN_TIMEOUT", "9")
	t.Setenv("TUNNELD_HOOKS_BRIEF_TIMEOUT", "1")
	envDir := t.TempDir()
	t.Setenv(v1.HooksDirEnv, envDir)
	s := serve(t, WithLog(slog.New(slog.NewTextHandler(&logged, nil))), WithTimeout("run", time.Second), WithTimeout("terminate", 3*time.Second), WithHooksDir("/nowhere"))
	for hook, want := range map[string]time.Duration{
		"suspend": 25 * time.Second, "ready": 90 * time.Second, "resume": 60 * time.Second, "brief": time.Second,
		"snap-shot": 7 * time.Second, "run": 9 * time.Second, "terminate": 3 * time.Second, "validate": time.Hour,
	} {
		if got := s.h.limit(hook); got != want {
			t.Errorf("limit(%s) = %v, want %v", hook, got, want)
		}
	}
	if !strings.Contains(logged.String(), "TUNNELD_HOOKS_RESUME_TIMEOUT") {
		t.Errorf("no warning for a timeout past the ceiling: %q", logged.String())
	}
	if s.h.hooksDir != envDir {
		t.Errorf("hooks.d = %q, want %s's %q over the option's", s.h.hooksDir, v1.HooksDirEnv, envDir)
	}
	t.Setenv(v1.HooksDirEnv, "")

	for _, bad := range []string{"0", "-1", "999ms", "0.5s", "abc", ""} {
		t.Run(bad, func(t *testing.T) {
			t.Setenv("TUNNELD_HOOKS_SUSPEND_TIMEOUT", bad)
			_, err := New(WithDir(t.TempDir()), WithListener(listen(t))).Serve(t.Context())
			if !errors.Is(err, v1.ErrInvalidEnv) || !strings.Contains(err.Error(), "TUNNELD_HOOKS_SUSPEND_TIMEOUT") {
				t.Errorf("Serve with %q = %v, want ErrInvalidEnv naming the variable", bad, err)
			}
		})
	}
}

// TestLifecycleRequests pins what reaches the scripts: a POST of a hook
// named as hooks are named, any such name, one added later included (on
// Windows, where scripts aren't run, a 501); a GET a 405, a body that stalls
// answered out of time at the limit, a relative hooks.d tunneld's working
// directory's, a name that isn't one a 404, a body over the limit a 413 with
// nothing run; no directory, or an empty one, a 200.
func TestLifecycleRequests(t *testing.T) {
	if runtime.GOOS == "windows" {
		s := serve(t, WithHooksDir(t.TempDir()))
		if code, body := post(t, s, "suspend", ""); code != 501 {
			t.Errorf("a hook on Windows = %d %q, want 501", code, body)
		}
		return
	}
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

	// A caller that stalls in its body is answered at the hook's limit.
	s = serve(t, WithHooksDir(dir), WithTimeout("stall", 300*time.Millisecond))
	conn, err := net.Dial("tcp", strings.TrimPrefix(strings.TrimSuffix(s.base, "/_tunneld"), "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	start := time.Now()
	_, _ = io.WriteString(conn, "POST "+LifecyclePaths["aws.microvm"]+"stall HTTP/1.1\r\nHost: x\r\nContent-Length: 100\r\n\r\nabc")
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	res, err = http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("a stalled body was never answered: %v", err)
	}
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode != 500 || !strings.Contains(string(b), "out of time reading the body") || time.Since(start) > 2*time.Second {
		t.Errorf("a stalled body = %d %q after %v, want 500 out of time by its limit", res.StatusCode, b, time.Since(start))
	}

	// A relative hooks.d is tunneld's working directory's, though scripts
	// run from /.
	t.Chdir(filepath.Dir(dir))
	s = serve(t, WithHooksDir(filepath.Base(dir)))
	_ = os.Remove(ran)
	if code, body := post(t, s, "relative", ""); code != 200 {
		t.Errorf("a relative hooks.d = %d %q, want its scripts run", code, body)
	}
	if b, _ := os.ReadFile(ran); string(b) != "relative\n" {
		t.Errorf("ran = %q, want relative", b)
	}
}

// TestLifecycleScripts pins which scripts run and how: executable regular
// files, links to them followed, named as run-parts --lsbsysinit takes them,
// an executable skipped for its name said at info, in byte-wise
// order, the directory read again for every hook; each as <script> <hook>
// from /, its own copy of the body on stdin, its output on the records'
// stream behind its name and the hook.
func TestLifecycleScripts(t *testing.T) {
	needsSh(t)
	dir, out := t.TempDir(), t.TempDir()
	log := filepath.Join(out, "log")
	var logged lockedBuffer
	s := serve(t, WithHooksDir(dir), WithLog(slog.New(slog.NewTextHandler(&logged, nil))))
	each := `printf '%s %s %s %s ' "$(basename "$0")" "$1" "$TUNNELD_HOOK" "$PWD" >> ` + log + `; cat >> ` + log + `; echo >> ` + log
	script(t, dir, "20-b", each+"; echo said-b; printf partial")
	script(t, dir, "10-a", each+"; echo said-a >&2")
	script(t, dir, "Z9", each)
	script(t, dir, "my.pkg-hook", each)
	_ = os.Symlink(filepath.Join(dir, "10-a"), filepath.Join(dir, "15-link"))
	for _, skipped := range []string{"README.md", ".hidden", "30-c.bak", "40-d.dpkg-old", "50-app.sh"} {
		script(t, dir, skipped, `echo ran >> `+log)
	}
	_ = os.WriteFile(filepath.Join(dir, "50-not-exec"), []byte("#!/bin/sh\necho ran >> "+log+"\n"), 0o644)
	_ = os.Mkdir(filepath.Join(dir, "60-dir"), 0o755)

	if code, body := post(t, s, "suspend", "BODY"); code != 200 {
		t.Fatalf("suspend = %d %q", code, body)
	}
	b, _ := os.ReadFile(log)
	want := "10-a suspend suspend / BODY\n15-link suspend suspend / BODY\n20-b suspend suspend / BODY\nZ9 suspend suspend / BODY\nmy.pkg-hook suspend suspend / BODY\n"
	if string(b) != want {
		t.Errorf("ran:\n%s\nwant:\n%s", b, want)
	}
	for _, line := range []string{"hooks.d/10-a suspend: said-a\n", "hooks.d/20-b suspend: said-b\n", "hooks.d/20-b suspend: partial\n"} {
		if !strings.Contains(s.logged.String(), line) {
			t.Errorf("logged %q, want %q", s.logged.String(), line)
		}
	}

	if !strings.Contains(logged.String(), "level=INFO") || !strings.Contains(logged.String(), "50-app.sh") {
		t.Errorf("logged %q, want 50-app.sh's skipping said at info", logged.String())
	}
	if strings.Contains(logged.String(), "level=INFO msg=\"hooks.d: skipped for its name, which run-parts --lsbsysinit would not run\" path="+filepath.Join(dir, "50-not-exec")) {
		t.Error("a file that isn't executable was said at info")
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
// signal ended 128 plus the signal, one that won't start a shell's 127 or
// 126; terminate running every script anyway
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
	_ = os.WriteFile(filepath.Join(dir, "01-nointerp"), []byte("#!/no/such/interpreter\n"), 0o755)
	if code, body := post(t, s, "resume", ""); code != 500 || !strings.Contains(body, "01-nointerp resume: exit status 127") {
		t.Errorf("a missing interpreter = %d %q, want 500 with 127, as a shell says it", code, body)
	}
}

// TestLifecycleTime pins a hook's time: its limit ends the running script,
// SIGTERM within the grace of it, or halfway for a limit under two graces,
// and SIGKILL at it, a child of its that ignored SIGTERM killed with it; a
// script that heeds SIGTERM by exiting 0 has finished,
// but no script starts once its SIGTERM would be due; and the scripts after
// it never run, answered at the limit, 503 on ready and 500 elsewhere; a
// request that closes ends its script's session; a hook waits for the one
// before it.
func TestLifecycleTime(t *testing.T) {
	needsSh(t)
	dir, out := t.TempDir(), t.TempDir()
	log := filepath.Join(out, "log")
	runCeiling, buildCeiling = 3*time.Second, 3*time.Second
	t.Cleanup(func() { runCeiling, buildCeiling = 60*time.Second, 3600*time.Second })
	s := serve(t, WithHooksDir(dir), WithTimeout("suspend", 2400*time.Millisecond), WithTimeout("brief", 1600*time.Millisecond), WithTimeout("waiter", 500*time.Millisecond))
	s.h.grace = time.Second
	script(t, dir, "10-slow", `trap 'echo "term $1" >> `+log+`; [ "$1" = graceful ] && exit 0; exit 9' TERM
[ "$1" = stubborn ] && trap '' TERM
[ "$1" = orphan ] && sh -c 'trap "" TERM; echo $$ > `+filepath.Join(out, "orphan")+`; while :; do sleep 0.1; done' &
echo $$ > `+filepath.Join(out, "pid")+`
sleep 30 & echo $! > `+filepath.Join(out, "child")+`
wait; while :; do sleep 0.1; done`)
	script(t, dir, "20-after", `echo "after $1" >> `+log)

	for _, want := range []struct {
		hook  string
		code  int
		limit time.Duration
	}{
		{"suspend", 500, 2400 * time.Millisecond}, {"brief", 500, 1600 * time.Millisecond}, {"ready", 503, 3 * time.Second}, {"stubborn", 500, 3 * time.Second},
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
		if n, _ := strconv.Atoi(strings.TrimSpace(string(pid))); n == 0 || !gone(n) {
			t.Errorf("%s: its script, %q, still runs", hook, pid)
		}
		child, _ := os.ReadFile(filepath.Join(out, "child"))
		if n, _ := strconv.Atoi(strings.TrimSpace(string(child))); n == 0 || !gone(n) {
			t.Errorf("%s: the child its script started, %q, still runs", hook, child)
		}
	}
	if code, body := post(t, s, "orphan", ""); code != 500 {
		t.Errorf("orphan = %d %q, want 500 out of time", code, body)
	}
	orphan, _ := os.ReadFile(filepath.Join(out, "orphan"))
	on, _ := strconv.Atoi(strings.TrimSpace(string(orphan)))
	if on == 0 || !gone(on) {
		t.Errorf("a child that ignored SIGTERM, %q, outlived its script's time", orphan)
	}

	code, body := post(t, s, "graceful", "")
	if code != 500 || !strings.Contains(body, "20-after graceful: not started, out of time") {
		t.Errorf("graceful = %d %q, want 10-slow finished and 20-after not started", code, body)
	}
	b, _ := os.ReadFile(log)
	if string(b) != "term suspend\nterm brief\nterm ready\nterm orphan\nterm graceful\n" {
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

	script(t, dir, "20-after", `sleep 1`)
	go post(t, s, "hold", "")
	time.Sleep(100 * time.Millisecond)
	if code, body := post(t, s, "waiter", ""); code != 500 || body != "hooks.d waiter: out of time waiting on another hook, its limit 500ms\n" {
		t.Errorf("a hook out of time waiting = %d %q", code, body)
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// gone is whether process pid has ended within a second: a killed process is
// still there until its new parent reaps it.
func gone(pid int) bool {
	for deadline := time.Now().Add(time.Second); alive(pid) && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
	}
	return !alive(pid)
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
			_, err := New(WithDir(t.TempDir()), WithListener(listen(t))).Serve(t.Context())
			if !errors.Is(err, v1.ErrInvalidEnv) || !strings.Contains(err.Error(), PathsEnv) {
				t.Errorf("Serve with %q = %v, want ErrInvalidEnv naming %s", bad, err, PathsEnv)
			}
		})
	}
	t.Setenv(PathsEnv, "")
	if _, err := New(WithDir(t.TempDir()), WithLifecyclePaths("nope"), WithListener(listen(t))).Serve(t.Context()); err == nil {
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

// TestLifecycleLeavesNothing pins that a hook leaves nothing of its own
// running once answered, though its script left a child holding stdin, a
// body bigger than the pipe holds unread.
func TestLifecycleLeavesNothing(t *testing.T) {
	needsSh(t)
	dir := t.TempDir()
	script(t, dir, "10-child", `sleep 3 >/dev/null 2>&1 &`)
	s := serve(t, WithHooksDir(dir))
	if code, body := post(t, s, "run", strings.Repeat("x", 512<<10)); code != 200 {
		t.Fatalf("run = %d %q", code, body)
	}
	var stacks string
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		buf := make([]byte, 1<<20)
		if stacks = string(buf[:runtime.Stack(buf, true)]); !strings.Contains(stacks, "(*HooksImpl).run") {
			return
		}
	}
	t.Errorf("a hook's goroutines outlive it:\n%s", stacks)
}

// TestLifecycleDrivesTheRun pins the run hook starting the run: Lifecycle.Run
// before the scripts, and again on a second run hook, the other hooks never;
// a run hook before the run has handed its Lifecycle over waits for it, and
// one it never comes for is answered out of time with no script run; a Run
// that fails is the answer, with no script run.
func TestLifecycleDrivesTheRun(t *testing.T) {
	needsSh(t)
	dir, out := t.TempDir(), t.TempDir()
	log := filepath.Join(out, "log")
	script(t, dir, "10-script", `echo "script $1" >> `+log)

	s := serveBare(t, WithHooksDir(dir))
	l := &fakeStart{log: log}
	s.h.Handle(t.Context(), l.Run)
	if code, body := post(t, s, "run", ""); code != 200 {
		t.Fatalf("run = %d %q", code, body)
	}
	if code, _ := post(t, s, "suspend", ""); code != 200 || l.count() != 1 {
		t.Errorf("suspend = %d, Run %d times; want 200 and Run untouched", code, l.count())
	}
	if code, _ := post(t, s, "run", ""); code != 200 || l.count() != 2 {
		t.Errorf("a second run = %d, Run %d times; want 200 and Run again", code, l.count())
	}
	if b, _ := os.ReadFile(log); string(b) != "lifecycle run\nscript run\nscript suspend\nlifecycle run\nscript run\n" {
		t.Errorf("ran:\n%s\nwant the run's part before the scripts', on run alone", b)
	}

	s = serveBare(t, WithHooksDir(dir))
	l = &fakeStart{}
	answered := make(chan int, 1)
	go func() { code, _ := post(t, s, "run", ""); answered <- code }()
	time.Sleep(200 * time.Millisecond)
	select {
	case code := <-answered:
		t.Fatalf("run answered %d before the run handed its lifecycle over", code)
	default:
	}
	s.h.Handle(t.Context(), l.Run)
	if code := <-answered; code != 200 || l.count() != 1 {
		t.Errorf("run before Handle = %d, Run %d times; want it waited for, then 200", code, l.count())
	}

	_ = os.Remove(log)
	s = serveBare(t, WithHooksDir(dir), WithTimeout("run", 300*time.Millisecond))
	if code, body := post(t, s, "run", ""); code != 500 || body != "tunneld run: out of time waiting for the run to hand its lifecycle over, its limit 300ms\n" {
		t.Errorf("run with no lifecycle handed over = %d %q", code, body)
	}

	s = serveBare(t, WithHooksDir(dir))
	s.h.Handle(t.Context(), (&fakeStart{err: errors.New("no tunnel today")}).Run)
	if code, body := post(t, s, "run", ""); code != 500 || !strings.Contains(body, "tunneld run: no tunnel today") {
		t.Errorf("run whose Run fails = %d %q, want 500 saying why", code, body)
	}
	if b, _ := os.ReadFile(log); len(b) != 0 {
		t.Errorf("scripts ran though the run did not start: %q", b)
	}
}

// TestLifecycleDrivesTheLiveRun pins which run a run hook starts: the one
// whose Lifecycle was handed over last, while its context lasts; once that
// run has ended, a run hook answers that, and a run that follows on the same
// hooks is driven in its place. A run hook waiting for the handover holds
// no other hook up, and a hooks.d that can't be read holds no tunnel back.
func TestLifecycleDrivesTheLiveRun(t *testing.T) {
	needsSh(t)
	dir := t.TempDir()
	s := serveBare(t, WithHooksDir(dir))

	answered := make(chan int, 1)
	go func() { code, _ := post(t, s, "run", ""); answered <- code }()
	time.Sleep(100 * time.Millisecond)
	start := time.Now()
	if code, _ := post(t, s, "suspend", ""); code != 200 || time.Since(start) > time.Second {
		t.Errorf("suspend beside a run waiting for the handover = %d after %v, want 200 at once", code, time.Since(start))
	}

	first, end := context.WithCancel(t.Context())
	l1 := &fakeStart{}
	s.h.Handle(first, l1.Run)
	if code := <-answered; code != 200 || l1.count() != 1 {
		t.Fatalf("run = %d, Run %d times; want the waiting run hook to start it", code, l1.count())
	}
	end()
	time.Sleep(50 * time.Millisecond)
	if code, body := post(t, s, "run", ""); code != 500 || !strings.Contains(body, "tunneld run: the run has ended") {
		t.Errorf("run after the run ended = %d %q, want 500 saying so", code, body)
	}
	l2 := &fakeStart{}
	s.h.Handle(t.Context(), l2.Run)
	if code, _ := post(t, s, "run", ""); code != 200 || l2.count() != 1 || l1.count() != 1 {
		t.Errorf("run with a second run handed over = %d, Run %d and %d times; want the second driven", code, l1.count(), l2.count())
	}

	if os.Geteuid() == 0 {
		return
	}
	locked := filepath.Join(t.TempDir(), "hooks.d")
	_ = os.Mkdir(locked, 0o000)
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	s = serveBare(t, WithHooksDir(locked))
	l := &fakeStart{}
	s.h.Handle(t.Context(), l.Run)
	if code, body := post(t, s, "run", ""); code != 500 || !strings.Contains(body, "hooks.d:") || l.count() != 1 {
		t.Errorf("run with hooks.d unreadable = %d %q, Run %d times; want the run started and the 500 the scripts'", code, body, l.count())
	}
}

// b64 is s in base64, as a run payload is sent.
func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

// TestRunEnv pins the env a run hook's body hands tunneld: its payload, the
// base64 of JSON {"env": {...}}, every name in env and nothing else in it;
// taken from the body's runHookPayload, or the whole body when it has none;
// nothing for plain JSON, a payload that won't decode or parse, or one with
// no env, each with why, and an empty body with none. The run hook hands it
// to the run, the scripts still get the payload as sent, and a body with
// nothing usable is warned of, never with what it held.
func TestRunEnv(t *testing.T) {
	envelope := func(payload string) string {
		b, _ := json.Marshal(map[string]string{"microvmId": "mvm-1", "runHookPayload": payload})
		return string(b)
	}
	const payload = `{"env":{"LIBTUNNEL__CLOUDFLARE_RECORD_ID":"abc","TUNNELD_X":"t","APP":"x"},"secrets":{"TOKEN":"s"}}`
	want := map[string]string{"LIBTUNNEL__CLOUDFLARE_RECORD_ID": "abc", "TUNNELD_X": "t", "APP": "x"}
	for name, tc := range map[string]struct {
		body string
		want map[string]string
		why  string
	}{
		"the envelope":                {envelope(b64(payload)), want, ""},
		"a bare body":                 {b64(payload), want, ""},
		"a bare body, a newline":      {b64(payload) + "\n", want, ""},
		"secrets alone":               {envelope(b64(`{"env":{},"secrets":{"T":"t"}}`)), nil, "runHookPayload has no env"},
		"plain JSON in the envelope":  {envelope(payload), nil, "runHookPayload is not base64"},
		"plain JSON as the body":      {payload, nil, "the body is not base64"},
		"not base64":                  {envelope("tenant-42!"), nil, "runHookPayload is not base64"},
		"base64 of something else":    {envelope(b64("tenant-42")), nil, `runHookPayload is not the base64 of JSON {"env": {...}} with string values`},
		"no env":                      {envelope(b64(`{"other":1}`)), nil, "runHookPayload has no env"},
		"not strings":                 {envelope(b64(`{"env":{"N":1}}`)), nil, `runHookPayload is not the base64 of JSON {"env": {...}} with string values`},
		"an empty payload":            {envelope(""), nil, "runHookPayload is empty"},
		"an envelope with no payload": {`{"microvmId":"mvm-1"}`, nil, "the body is not base64"},
		"no body":                     {"", nil, ""},
	} {
		if got, why := runEnv([]byte(tc.body)); !maps.Equal(got, tc.want) || why != tc.why {
			t.Errorf("%s: runEnv = %v, %q; want %v, %q", name, got, why, tc.want, tc.why)
		}
	}

	needsSh(t)
	dir, out := t.TempDir(), filepath.Join(t.TempDir(), "seen")
	script(t, dir, "10-see", `printf '%s' "$TUNNELD_HOOK_RUN_HOOK_PAYLOAD" > `+out)
	s := serve(t, WithHooksDir(dir))
	encoded := b64(payload)
	if code, _ := post(t, s, "run", envelope(encoded)); code != 200 {
		t.Fatalf("run = %d", code)
	}
	s.run.mu.Lock()
	got := s.run.env
	s.run.mu.Unlock()
	if !maps.Equal(got, want) {
		t.Errorf("the run was handed %v, want the payload's env", got)
	}
	if seen, _ := os.ReadFile(out); string(seen) != encoded {
		t.Errorf("the script saw %q, want the payload as sent", seen)
	}

	// A body with nothing usable in it is said, why and never what it held,
	// and run still answers 200; a usable one says nothing.
	var logged lockedBuffer
	s = serve(t, WithHooksDir(t.TempDir()), WithLog(slog.New(slog.NewTextHandler(&logged, nil))))
	if code, _ := post(t, s, "run", envelope(`{"env":{"LIBTUNNEL__CLOUDFLARE_RECORD_ID":"SENTINEL-VALUE"}}`)); code != 200 {
		t.Errorf("run with an unusable payload = %d, want 200", code)
	}
	if got := logged.String(); !strings.Contains(got, "level=WARN") || !strings.Contains(got, "runHookPayload is not base64") || strings.Contains(got, "SENTINEL") {
		t.Errorf("logged %q, want a warning saying why, holding nothing of the payload", got)
	}
	logged = lockedBuffer{}
	s = serve(t, WithHooksDir(t.TempDir()), WithLog(slog.New(slog.NewTextHandler(&logged, nil))))
	post(t, s, "run", envelope(encoded))
	if strings.Contains(logged.String(), "carried no env") {
		t.Errorf("logged %q for a usable payload", logged.String())
	}
}
