package hooks

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	v1 "github.com/tunnel-pizza/tunneld/v1"
	"github.com/tunnel-pizza/tunneld/v1alpha1/tunnel"
	"github.com/tunnel-pizza/tunneld/v1alpha1/util/envutil"
)

// LifecyclePaths are where microVM providers post their lifecycle hooks, by
// provider, each hook by name under its path: POST <path><hook>. Every one
// is always served; PathsEnv and WithLifecyclePaths add others, each
// answered alike.
var LifecyclePaths = map[string]string{
	"aws.microvm": "/aws/lambda-microvms/runtime/v1/",
}

// PathsEnv names, comma-separated, the lifecycle paths served beside
// LifecyclePaths.
const PathsEnv = "TUNNELD_HOOKS_PATHS"

// DefaultHooksDir is where the scripts answering a hook are, unless
// v1.HooksDirEnv or WithHooksDir names another.
const DefaultHooksDir = "/etc/tunneld/hooks.d"

// hookEnv names the hook a script is run for. hookEnv_<FIELD> carries each
// string field of the hook's JSON body.
const hookEnv = "TUNNELD_HOOK"

// timeoutPrefix and timeoutSuffix make a hook's timeout variable around its
// name: TUNNELD_HOOKS_SUSPEND_TIMEOUT.
const (
	timeoutPrefix = "TUNNELD_HOOKS_"
	timeoutSuffix = "_TIMEOUT"
)

// notYet is the exit status a script asks for more time with, EX_TEMPFAIL,
// answered 503.
const notYet = 75

var (
	hookName  = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	pathChars = regexp.MustCompile(`^/[A-Za-z0-9._~/-]*$`)
	// scriptNames are run-parts --lsbsysinit's: LANANA's, the LSB's
	// hierarchical names, and Debian's cron names.
	scriptNames = []*regexp.Regexp{
		regexp.MustCompile(`^[a-z0-9]+$`),
		regexp.MustCompile(`^_?([a-z0-9_.]+-)+[a-z0-9]+$`),
		regexp.MustCompile(`^[a-zA-Z0-9_-]+$`),
	}
)

// buildCeiling and runCeiling are the longest a provider waits for a hook:
// ready and validate's, and every other hook's. A hook is never held past
// its ceiling. minTimeout is the shortest timeout a variable may set, the
// provider's own least.
var (
	buildCeiling = 3600 * time.Second
	runCeiling   = 60 * time.Second
	minTimeout   = time.Second
)

// maxBody bounds a hook's body, maxField a body field passed in the
// environment (Linux takes no longer string there), tailSize what of a failed
// script's stderr its answer carries, and settle how long a script's output
// may still arrive once it has exited, from a child it left holding the pipe.
var (
	maxBody  = int64(1 << 20)
	maxField = 64 << 10
	tailSize = 4 << 10
	settle   = 250 * time.Millisecond
)

// TimeoutEnv is the variable naming hook's timeout:
// TUNNELD_HOOKS_SUSPEND_TIMEOUT for suspend.
func TimeoutEnv(hook string) string {
	name, _ := upperSnake(hook)
	return timeoutPrefix + name + timeoutSuffix
}

// WithHooksDir replaces where the scripts answering a hook are, unless
// v1.HooksDirEnv names another.
func WithHooksDir(dir string) Option { return func(h *HooksImpl) { h.hooksDir = dir } }

// WithLifecyclePaths adds lifecycle paths served beside LifecyclePaths,
// each a prefix its hooks are posted under by name.
func WithLifecyclePaths(paths ...string) Option {
	return func(h *HooksImpl) { h.paths = append(h.paths, paths...) }
}

// WithTimeout sets how long hook may take, unless its variable sets another.
// It is held to the hook's ceiling, but not to the variable's least.
func WithTimeout(hook string, d time.Duration) Option {
	return func(h *HooksImpl) {
		name, _ := upperSnake(hook)
		if h.timeouts == nil {
			h.timeouts = map[string]time.Duration{}
		}
		h.timeouts[name] = d
	}
}

// configure settles what the hooks need from the environment before the
// listener opens: the scripts' directory, the lifecycle paths, and each
// hook's timeout, the environment's over the options', refusing a path that
// isn't one, or a timeout variable that is not whole seconds or a duration of
// at least minTimeout.
func (h *HooksImpl) configure() error {
	var served []string
	add := func(p string) error {
		p = strings.TrimSpace(p)
		if p == "" {
			return nil
		}
		if !strings.HasSuffix(p, "/") {
			p += "/"
		}
		switch {
		case !pathChars.MatchString(p), path.Clean(p) != strings.TrimSuffix(p, "/") && p != "/":
			return fmt.Errorf("%q is not a clean absolute path", p)
		case strings.HasPrefix(p, v1.ControlPath):
			return fmt.Errorf("%q is under %s, tunneld's own", p, v1.ControlPath)
		}
		if !slices.Contains(served, p) {
			served = append(served, p)
		}
		return nil
	}
	for _, provider := range slices.Sorted(maps.Keys(LifecyclePaths)) {
		if err := add(LifecyclePaths[provider]); err != nil {
			return fmt.Errorf("lifecycle path of %s: %w", provider, err)
		}
	}
	for _, p := range h.paths {
		if err := add(p); err != nil {
			return fmt.Errorf("lifecycle path: %w", err)
		}
	}
	if env := os.Getenv(PathsEnv); env != "" {
		for p := range strings.SplitSeq(env, ",") {
			if err := add(p); err != nil {
				return fmt.Errorf("%s=%q: %w: %w", PathsEnv, env, v1.ErrInvalidEnv, err)
			}
		}
	}
	h.served = served

	if dir := os.Getenv(v1.HooksDirEnv); dir != "" {
		h.hooksDir = dir
	} else if h.hooksDir == "" {
		h.hooksDir = DefaultHooksDir
	}
	// Scripts run from /, so a relative directory is settled here, from
	// tunneld's own working directory.
	dir, err := filepath.Abs(h.hooksDir)
	if err != nil {
		return fmt.Errorf("hooks.d: %w", err)
	}
	h.hooksDir = dir
	limits := maps.Clone(h.timeouts)
	if limits == nil {
		limits = map[string]time.Duration{}
	}
	for _, kv := range os.Environ() {
		name, value, _ := strings.Cut(kv, "=")
		if len(name) <= len(timeoutPrefix)+len(timeoutSuffix) || !strings.HasPrefix(name, timeoutPrefix) || !strings.HasSuffix(name, timeoutSuffix) {
			continue
		}
		hook := name[len(timeoutPrefix) : len(name)-len(timeoutSuffix)]
		d, err := parseTimeout(value)
		if err != nil {
			return fmt.Errorf("%s=%q: %w: %w", name, value, v1.ErrInvalidEnv, err)
		}
		limits[hook] = d
	}
	for hook, d := range limits {
		if c := ceiling(hook); d > c {
			h.log.Warn("a hook's timeout is past its ceiling, held to it", "env", timeoutPrefix+hook+timeoutSuffix, "timeout", d, "ceiling", c)
			limits[hook] = c
		}
	}
	h.limits = limits
	return nil
}

// parseTimeout is value as whole seconds, the provider's unit, or a Go duration, of
// at least minTimeout.
func parseTimeout(value string) (time.Duration, error) {
	d, err := time.ParseDuration(value)
	if n, nerr := strconv.Atoi(value); nerr == nil {
		d, err = time.Duration(n)*time.Second, nil
	}
	if err != nil {
		return 0, errors.New("not whole seconds or a duration")
	}
	if d < minTimeout {
		return 0, fmt.Errorf("under %s", minTimeout)
	}
	return d, nil
}

// ceiling is the longest a provider waits for a hook, by its variable's
// name: an hour for the build's, a minute for the rest, a name a provider
// adds later included.
func ceiling(name string) time.Duration {
	if name == "READY" || name == "VALIDATE" {
		return buildCeiling
	}
	return runCeiling
}

// limit is how long hook may take: its timeout when one is set, else its
// ceiling.
func (h *HooksImpl) limit(hook string) time.Duration {
	name, _ := upperSnake(hook)
	if d, ok := h.limits[name]; ok {
		return d
	}
	return ceiling(name)
}

// outcome is how one script ended.
type outcome struct {
	label string
	code  int
	// late is set when the hook's limit ended it: SIGTERM'd and not exiting
	// 0 by the limit. gone is set when the request closing did.
	late, gone bool
	tail       []byte
}

// lifecycle answers a lifecycle hook: the scripts in the hooks' directory
// run in name order, one at a time, as <script> <hook>. 200 once every one
// has exited 0, or there are none; a script exiting 75 stops the hook with a
// 503, any other failure with a 500 naming it. terminate runs every script
// regardless and names its first failure. The hook's limit ends the running
// script and the hook, and no script starts once its SIGTERM would be due: a
// 503 on ready and validate, which the provider asks again, and a 500 on the
// rest. A request that closes ends them with no answer. Hooks are answered
// one at a time. Where scripts can't be run, every hook is a 501.
func (h *HooksImpl) lifecycle(w http.ResponseWriter, r *http.Request) {
	hook := r.PathValue("hook")
	if !hookName.MatchString(hook) {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "a hook is a POST", http.StatusMethodNotAllowed)
		return
	}
	if !runsScripts {
		http.Error(w, "lifecycle hooks are not run on "+runtime.GOOS, http.StatusNotImplemented)
		return
	}
	limit := h.limit(hook)
	deadline := time.Now().Add(limit)
	late := func(label, why string) {
		code := http.StatusInternalServerError
		if hook == "ready" || hook == "validate" {
			code = http.StatusServiceUnavailable
		}
		h.log.Info("hook", "hook", hook, "status", code, "script", label, "limit", limit)
		http.Error(w, fmt.Sprintf("%s: %s, its limit %s", label, why, limit), code)
	}

	// The body is read within the hook's limit too: a caller that stalls
	// in it holds nothing past it.
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(deadline)
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if mbe := (*http.MaxBytesError)(nil); errors.As(err, &mbe) {
		http.Error(w, fmt.Sprintf("a hook's body is at most %d bytes", maxBody), http.StatusRequestEntityTooLarge)
		return
	} else if errors.Is(err, os.ErrDeadlineExceeded) {
		// The deadline stays, so the rest of the body is never waited for.
		late("hooks.d "+hook, "out of time reading the body")
		return
	} else if err != nil {
		return
	}
	_ = rc.SetReadDeadline(time.Time{})

	wait := time.NewTimer(time.Until(deadline))
	defer wait.Stop()
	// A run hook that comes before the run has handed its Lifecycle over
	// waits for it, holding no other hook up.
	if hook == "run" {
		select {
		case <-h.handled:
		case <-r.Context().Done():
			return
		case <-wait.C:
			late("tunneld "+hook, "out of time waiting for the run to hand its lifecycle over")
			return
		}
	}
	select {
	case h.life <- struct{}{}:
		defer func() { <-h.life }()
	case <-r.Context().Done():
		return
	case <-wait.C:
		late("hooks.d "+hook, "out of time waiting on another hook")
		return
	}

	// The run's part comes first, so the create request and the scripts go on together,
	// and a hooks.d that can't be read holds no tunnel back: for run, the
	// tunnel's start.
	if err := h.drive(r.Context(), deadline, hook, body); err != nil {
		if r.Context().Err() == nil {
			late("tunneld "+hook, err.Error())
		}
		return
	}
	scripts, err := h.scripts()
	if err != nil {
		h.log.Warn("hook", "hook", hook, "err", err)
		http.Error(w, "hooks.d: "+err.Error(), http.StatusInternalServerError)
		return
	}
	env, dropped := hookEnviron(hook, body)
	for _, field := range dropped {
		h.log.Warn("a hook's body field is too long for the environment, on stdin only", "hook", hook, "field", field, "max", maxField)
	}
	grace := min(h.grace, limit/2)
	var failed *outcome
	for _, script := range scripts {
		if time.Until(deadline) <= grace {
			label := "hooks.d/" + filepath.Base(script) + " " + hook
			h.line(label, fmt.Sprintf("not started, out of time, its limit %s", limit))
			late(label, "not started, out of time")
			return
		}
		o := h.run(r.Context(), deadline, grace, limit, script, hook, env, body)
		switch {
		case o.gone:
			h.log.Info("hook", "hook", hook, "script", o.label, "err", "request closed")
			return
		case o.late:
			late(o.label, "out of time")
			return
		case o.code != 0 && failed == nil:
			failed = &o
		}
		if failed != nil && hook != "terminate" {
			break
		}
	}
	switch {
	case failed == nil:
		h.log.Info("hook", "hook", hook, "status", http.StatusOK, "scripts", len(scripts))
		w.WriteHeader(http.StatusOK)
	case failed.code == notYet:
		h.log.Info("hook", "hook", hook, "status", http.StatusServiceUnavailable, "script", failed.label)
		http.Error(w, failed.label+": not yet (exit 75)", http.StatusServiceUnavailable)
	default:
		h.log.Info("hook", "hook", hook, "status", http.StatusInternalServerError, "script", failed.label, "code", failed.code)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = fmt.Fprintf(w, "%s: exit status %d\n%s", failed.label, failed.code, failed.tail)
	}
}

// scripts is what in the hooks' directory answers a hook, by name, byte-wise:
// executable regular files, or links to them, named as run-parts
// --lsbsysinit takes them. A directory that isn't there holds none. An
// executable skipped for its name is said at info, as it was likely meant to
// run.
func (h *HooksImpl) scripts() ([]string, error) {
	entries, err := os.ReadDir(h.hooksDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var scripts []string
	for _, e := range entries {
		path := filepath.Join(h.hooksDir, e.Name())
		info, err := os.Stat(path)
		switch {
		case err != nil || !info.Mode().IsRegular() || !executable(info):
			h.log.Debug("hooks.d: skipped", "path", path)
			continue
		case !lsbsysinit(e.Name()):
			h.log.Info("hooks.d: skipped for its name, which run-parts --lsbsysinit would not run", "path", path)
			continue
		}
		scripts = append(scripts, path)
	}
	return scripts, nil
}

// lsbsysinit is whether run-parts --lsbsysinit runs a file of this name: one
// of LANANA's, the LSB's hierarchical names, or Debian's cron names, never a
// package manager's leftover.
func lsbsysinit(name string) bool {
	for _, leftover := range []string{".dpkg-old", ".dpkg-dist", ".dpkg-new", ".dpkg-tmp"} {
		if strings.HasSuffix(name, leftover) {
			return false
		}
	}
	return slices.ContainsFunc(scriptNames, func(re *regexp.Regexp) bool { return re.MatchString(name) })
}

// scriptEnv are the names a script sees that no other program tunneld starts
// does: the hooks' address, so a script can reach the hooks' listener, and
// the tunnel's record, a run payload's included.
var scriptEnv = []string{v1.HooksAddrEnv, tunnel.RecordIDEnv}

// hookEnviron is a script's environment: tunneld's for a program it starts,
// without any TUNNELD_HOOK* of its own, with scriptEnv; then TUNNELD_HOOK,
// and TUNNELD_HOOK_<FIELD> for each string field of a JSON object body up to
// maxField long; the fields dropped for their length it answers by name.
func hookEnviron(hook string, body []byte) (env, dropped []string) {
	env = slices.DeleteFunc(envutil.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return name == hookEnv || strings.HasPrefix(name, hookEnv+"_") || slices.Contains(scriptEnv, name)
	})
	for _, name := range scriptEnv {
		if value, set := os.LookupEnv(name); set {
			env = append(env, name+"="+value)
		}
	}
	env = append(env, hookEnv+"="+hook)
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil {
		return env, nil
	}
	for _, field := range slices.Sorted(maps.Keys(fields)) {
		var value string
		name, ok := upperSnake(field)
		if !ok || json.Unmarshal(fields[field], &value) != nil || strings.ContainsRune(value, 0) {
			continue
		}
		if len(value) > maxField {
			dropped = append(dropped, field)
			continue
		}
		env = append(env, hookEnv+"_"+name+"="+value)
	}
	return env, dropped
}

// upperSnake is a camelCase or dashed name in UPPER_SNAKE: microvmId is
// MICROVM_ID, runHookPayload RUN_HOOK_PAYLOAD, URLPath URL_PATH, snap-shot
// SNAP_SHOT. A name with anything but letters, digits, _ and - has none.
func upperSnake(name string) (string, bool) {
	lower := func(c byte) bool { return c >= 'a' && c <= 'z' }
	upper := func(c byte) bool { return c >= 'A' && c <= 'Z' }
	digit := func(c byte) bool { return c >= '0' && c <= '9' }
	var b strings.Builder
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case lower(c):
			b.WriteByte(c - 'a' + 'A')
		case upper(c):
			if i > 0 && (lower(name[i-1]) || digit(name[i-1]) || upper(name[i-1]) && i+1 < len(name) && lower(name[i+1])) {
				b.WriteByte('_')
			}
			b.WriteByte(c)
		case digit(c):
			b.WriteByte(c)
		case c == '_' || c == '-':
			b.WriteByte('_')
		default:
			return "", false
		}
	}
	return b.String(), b.Len() > 0
}

// failed is o ended with code before it ran, err its tail.
func (o outcome) failed(code int, err error) outcome {
	o.code, o.tail = code, []byte(err.Error()+"\n")
	return o
}

// line writes one line on the records' stream, behind label.
func (h *HooksImpl) line(label, text string) {
	h.outMu.Lock()
	defer h.outMu.Unlock()
	w := h.out
	if h.lines != nil {
		w = h.lines
	}
	_, _ = fmt.Fprintf(w, "%s: %s\n", label, text)
}

// lineWriter passes what is written to it on a line at a time, behind its
// label; a line longer than tailSize is passed on in pieces.
type lineWriter struct {
	h     *HooksImpl
	label string
	buf   []byte
}

func (l *lineWriter) Write(p []byte) (int, error) {
	l.buf = append(l.buf, p...)
	for {
		i := bytes.IndexByte(l.buf, '\n')
		if i < 0 {
			if len(l.buf) > tailSize {
				l.flush()
			}
			return len(p), nil
		}
		l.h.line(l.label, string(l.buf[:i]))
		l.buf = l.buf[i+1:]
	}
}

// flush passes on what is left of a last line with no end.
func (l *lineWriter) flush() {
	if len(l.buf) > 0 {
		l.h.line(l.label, string(l.buf))
		l.buf = nil
	}
}

// tailBuffer keeps the last max bytes written to it.
type tailBuffer struct {
	mu  sync.Mutex
	max int
	b   []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if over := len(t.b) - t.max; over > 0 {
		t.b = t.b[over:]
	}
	return len(p), nil
}

func (t *tailBuffer) bytes() []byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.b)
}

// drive is the run's part in hook: the live run's start for run, by
// the deadline, with the env its body's runHookPayload carries; nothing for
// the other hooks. A run that has ended has nothing to start.
func (h *HooksImpl) drive(ctx context.Context, deadline time.Time, hook string, body []byte) error {
	if hook != "run" {
		return nil
	}
	h.drivenMu.Lock()
	l := h.driven
	h.drivenMu.Unlock()
	if l == nil {
		return errors.New("the run has ended")
	}
	// A body with nothing usable in it is said, never what it held: the
	// create goes out without what the payload was to carry.
	env, why := runEnv(body)
	if why != "" {
		h.log.Warn("the run hook's payload carried no env; the first create request goes without it", "why", why)
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	return (*l)(ctx, env)
}

// runEnv is the env a run hook's body hands tunneld: its payload, the
// string the microVM was run with (run-microvm --run-hook-payload), the
// base64 of JSON {"env": {...}, ...}, every name in env. The payload is the
// body's runHookPayload, the provider's documented envelope, or else the
// whole body. A body with no usable payload is nil, with why, in words that
// hold nothing of the body: one that won't decode (plain JSON among them),
// isn't such JSON, or has no env. An empty body is nil with no why: there
// was no payload to carry. The decoder passes over line breaks.
func runEnv(body []byte) (env map[string]string, why string) {
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, ""
	}
	encoded, from := string(body), "the body"
	var hook struct {
		RunHookPayload *string `json:"runHookPayload"`
	}
	if json.Unmarshal(body, &hook) == nil && hook.RunHookPayload != nil {
		encoded, from = *hook.RunHookPayload, "runHookPayload"
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	switch {
	case err != nil:
		return nil, from + " is not base64"
	case len(decoded) == 0:
		return nil, from + " is empty"
	}
	var payload struct {
		Env map[string]string `json:"env"`
	}
	if json.Unmarshal(decoded, &payload) != nil {
		return nil, from + ` is not the base64 of JSON {"env": {...}} with string values`
	}
	if len(payload.Env) == 0 {
		return nil, from + " has no env"
	}
	return payload.Env, ""
}
