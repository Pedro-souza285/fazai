package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/nathabonfim59/fazai/internal/tools"
)

// These tests drive a real stdio JSON-RPC child: the test binary re-executes itself through
// TestRPCProcessChild. Child processes are bounded (idle sleeps and immediate exits), and every
// process they start is killed on cleanup.

const (
	rpcFakeEnv    = "FAZAI_RPC_FAKE"
	rpcPidfileEnv = "FAZAI_RPC_PIDFILE"
	rpcTestSecret = "cap-secret-xyz"
)

type rpcFakeMsg struct {
	JSONRPC string          `json:"jsonrpc,omitempty"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

func rpcFakeWrite(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		os.Exit(2)
	}
	_, _ = os.Stdout.Write(append(b, '\n'))
}

func TestRPCProcessChild(t *testing.T) {
	scenario := os.Getenv(rpcFakeEnv)
	if scenario == "" {
		return
	}
	runRPCChild(scenario)
	os.Exit(0)
}

func runRPCChild(scenario string) {
	switch scenario {
	case "sleeper":
		time.Sleep(2 * time.Minute)
	case "echo":
		runRPCEcho(false)
	case "acp":
		runRPCEcho(true)
	case "finalexit":
		rpcFakeWrite(rpcFakeMsg{Method: "ready", Params: json.RawMessage(`{"n":1}`)})
		rpcFakeWrite(rpcFakeMsg{ID: json.RawMessage(`42`), Result: json.RawMessage(`{"ok":true}`)})
		rpcFakeWrite(rpcFakeMsg{ID: json.RawMessage(`"r-1"`), Result: json.RawMessage(`{"done":true}`)})
		os.Exit(0)
	case "manyexit":
		for i := 0; i < 8; i++ {
			rpcFakeWrite(rpcFakeMsg{
				ID:     json.RawMessage(strconv.Itoa(i)),
				Result: json.RawMessage(fmt.Sprintf(`{"i":%d}`, i)),
			})
		}
		os.Exit(0)
	case "manyexitdelayed":
		for i := 0; i < 8; i++ {
			rpcFakeWrite(rpcFakeMsg{
				ID:     json.RawMessage(strconv.Itoa(i)),
				Result: json.RawMessage(fmt.Sprintf(`{"i":%d}`, i)),
			})
		}
		time.Sleep(1300 * time.Millisecond)
		os.Exit(0)
	case "four":
		for i := 0; i < 4; i++ {
			rpcFakeWrite(rpcFakeMsg{
				ID:     json.RawMessage(strconv.Itoa(i)),
				Result: json.RawMessage(fmt.Sprintf(`{"i":%d}`, i)),
			})
		}
		os.Exit(0)
	case "finalnonewline":
		_, _ = os.Stdout.WriteString(`{"id":7,"result":{"ok":true}}`)
		os.Exit(0)
	case "truncated":
		_, _ = os.Stdout.WriteString(`{"id":8,"result":`)
		os.Exit(0)
	case "exitnonzero":
		rpcFakeWrite(rpcFakeMsg{ID: json.RawMessage(`1`), Result: json.RawMessage(`{"ok":true}`)})
		os.Exit(7)
	case "closeout":
		rpcFakeWrite(rpcFakeMsg{ID: json.RawMessage(`11`), Result: json.RawMessage(`{"final":true}`)})
		_ = os.Stdout.Close()
		time.Sleep(2 * time.Minute)
	case "closeoutexit":
		rpcFakeWrite(rpcFakeMsg{ID: json.RawMessage(`12`), Result: json.RawMessage(`{"final":true}`)})
		_ = os.Stdout.Close()
		time.Sleep(100 * time.Millisecond)
		os.Exit(7)
	case "straggler":
		cmd := exec.Command("sleep", "30")
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			os.Exit(2)
		}
		if pf := os.Getenv(rpcPidfileEnv); pf != "" {
			st, _ := rpcProcStartTime(cmd.Process.Pid)
			_ = os.WriteFile(pf, []byte(fmt.Sprintf("%d %s", cmd.Process.Pid, st)), 0o600)
		}
		rpcFakeWrite(rpcFakeMsg{
			Method: "straggler",
			Params: json.RawMessage(fmt.Sprintf(`{"pid":%d}`, cmd.Process.Pid)),
		})
		os.Exit(0)
	case "errorline":
		fmt.Fprintln(os.Stderr, os.Getenv("HTTPS_PROXY"), rpcTestSecret,
			"api_key=abc123456", "sk-ant-abcdef", "UNRECOGNIZED-TOKEN-998877 arbitrary stderr payload")
		_, _ = os.Stdout.WriteString("not json RAWMARKER123\n")
		time.Sleep(2 * time.Minute)
	case "oversizeline":
		_, _ = os.Stdout.WriteString(`{"id":1,"result":"` + strings.Repeat("a", maxLineBytes+1024) + `"}` + "\n")
		time.Sleep(2 * time.Minute)
	case "forbidden":
		rpcFakeWrite(rpcFakeMsg{
			Method: "item/tool",
			Params: json.RawMessage(`{"name":"shell","id":"t1"}`),
		})
		time.Sleep(2 * time.Minute)
	case "badid":
		_, _ = os.Stdout.WriteString(`{"id":{"bad":true},"result":{},"marker":"RAWMARKER123"}` + "\n")
		time.Sleep(2 * time.Minute)
	}
}

func runRPCEcho(acp bool) {
	in := bufio.NewReaderSize(os.Stdin, 64<<10)
	write := func(m rpcFakeMsg) {
		if acp {
			m.JSONRPC = "2.0"
		}
		rpcFakeWrite(m)
	}
	for {
		line, err := in.ReadBytes('\n')
		if len(line) > 0 {
			var req struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if json.Unmarshal(line, &req) == nil && req.Method != "" {
				switch req.Method {
				case "notify":
					write(rpcFakeMsg{Method: "notice", Params: req.Params})
					write(rpcFakeMsg{ID: req.ID, Result: json.RawMessage(`{"ok":true}`)})
				case "stderr":
					var msg string
					_ = json.Unmarshal(req.Params, &msg)
					fmt.Fprintln(os.Stderr, msg)
					write(rpcFakeMsg{ID: req.ID, Result: json.RawMessage(`{"ok":true}`)})
				default:
					res := req.Params
					if len(res) == 0 {
						res = json.RawMessage(`null`)
					}
					write(rpcFakeMsg{ID: req.ID, Result: res})
				}
			}
		}
		if err != nil {
			return
		}
	}
}

func rpcTestLaunch(t *testing.T, scenario string, cleanups *atomic.Int32) rpcLaunch {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return rpcLaunch{
		exe:  self,
		args: []string{"-test.run=^TestRPCProcessChild$"},
		env: []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + t.TempDir(),
			"LANG=C",
			rpcFakeEnv + "=" + scenario,
		},
		cwd: t.TempDir(),
		cleanup: func() error {
			cleanups.Add(1)
			return nil
		},
	}
}

func startRPCTest(t *testing.T, ctx context.Context, scenario string, mod func(*rpcLaunch)) (*rpcProcess, *atomic.Int32) {
	t.Helper()
	if ctx == nil {
		ctx = context.Background()
	}
	var cleanups atomic.Int32
	launch := rpcTestLaunch(t, scenario, &cleanups)
	if mod != nil {
		mod(&launch)
	}
	p, err := startRPCProcess(ctx, launch)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })
	return p, &cleanups
}

func rpcSend(t *testing.T, p *rpcProcess, v any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := p.send(ctx, v); err != nil {
		t.Fatalf("send: %v", err)
	}
}

func rpcRecv(t *testing.T, p *rpcProcess) rpcMessage {
	t.Helper()
	m, err := recvRPCTimeout(t, p, 10*time.Second)
	if err != nil {
		t.Fatalf("recv: %v", err)
	}
	return m
}

func recvRPCTimeout(t *testing.T, p *rpcProcess, d time.Duration) (rpcMessage, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	return p.recv(ctx)
}

func waitRPCDone(t *testing.T, p *rpcProcess, d time.Duration) {
	t.Helper()
	select {
	case <-p.Done():
	case <-time.After(d):
		t.Fatalf("process did not finish within %v", d)
	}
}

// rpcProcStartTime returns the kernel start time of pid, used to verify that a numeric pid read
// back from a file still names the process this test started before signalling it.
func rpcProcStartTime(pid int) (string, error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", err
	}
	s := string(b)
	i := strings.LastIndex(s, ") ")
	if i < 0 {
		return "", errors.New("unexpected /proc stat format")
	}
	fields := strings.Fields(s[i+2:])
	if len(fields) < 20 {
		return "", errors.New("short /proc stat")
	}
	return fields[19], nil
}

func rpcProcState(pid int) (string, error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", err
	}
	s := string(b)
	i := strings.LastIndex(s, ") ")
	if i < 0 {
		return "", errors.New("unexpected /proc stat format")
	}
	fields := strings.Fields(s[i+2:])
	if len(fields) == 0 {
		return "", errors.New("short /proc stat")
	}
	return fields[0], nil
}

// rpcPidfdAlive reports whether the process behind pidfd is still running: the poll event fires
// on exit (including zombie), so a timeout means it has not exited.
func rpcPidfdAlive(pidfd int, d time.Duration) bool {
	fds := []unix.PollFd{{Fd: int32(pidfd), Events: unix.POLLIN}}
	deadline := time.Now().Add(d)
	for {
		timeout := int(time.Until(deadline).Milliseconds())
		if timeout < 0 {
			timeout = 0
		}
		n, err := unix.Poll(fds, timeout)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return false
		}
		return n == 0
	}
}

// rpcKillOwnedPID sends SIGKILL only through a pidfd whose /proc start time still matches the
// recorded one, so a recycled numeric pid is never signalled.
func rpcKillOwnedPID(pidfile string) {
	b, err := os.ReadFile(pidfile)
	if err != nil {
		return
	}
	fields := strings.Fields(string(b))
	if len(fields) != 2 {
		return
	}
	pid, err := strconv.Atoi(fields[0])
	if err != nil || pid <= 0 {
		return
	}
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return
	}
	defer unix.Close(fd)
	st, err := rpcProcStartTime(pid)
	if err != nil || st != fields[1] {
		return
	}
	_ = unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0)
}

// waitRPCPIDDead accepts ESRCH or a zombie entry: a reparented grandchild may wait for init to
// reap it even though it is no longer running.
func waitRPCPIDDead(t *testing.T, pid int, d time.Duration) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		if b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)); err == nil {
			s := string(b)
			if i := strings.LastIndex(s, ") "); i >= 0 && i+2 < len(s) && s[i+2] == 'Z' {
				return
			}
		} else if errors.Is(err, os.ErrNotExist) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("process %d still running", pid)
}

func TestRPCFrameDecode(t *testing.T) {
	valid := []struct {
		name      string
		line      string
		id        string
		jsonrpc   string
		method    string
		params    string
		result    string
		errorCode int
		errorMsg  string
		hasID     bool
		hasError  bool
		hasResult bool
	}{
		{"versionless request", `{"id":1,"method":"initialize","params":{"a":1}}`, `1`, "", "initialize", `{"a":1}`, "", 0, "", true, false, false},
		{"versionless notification", `{"method":"note","params":[1]}`, "", "", "note", `[1]`, "", 0, "", false, false, false},
		{"versionless response", `{"id":123,"result":{"ok":true}}`, `123`, "", "", "", `{"ok":true}`, 0, "", true, false, true},
		{"acp request", `{"jsonrpc":"2.0","id":"abc","method":"session/new","params":{}}`, `"abc"`, "2.0", "session/new", `{}`, "", 0, "", true, false, false},
		{"acp notification", `{"jsonrpc":"2.0","method":"session/update","params":{}}`, "", "2.0", "session/update", `{}`, "", 0, "", false, false, false},
		{"acp null result", `{"jsonrpc":"2.0","id":7,"result":null}`, `7`, "2.0", "", "", `null`, 0, "", true, false, true},
		{"large integer id stays raw", `{"id":123456789012345678901234567890,"result":{}}`, `123456789012345678901234567890`, "", "", "", `{}`, 0, "", true, false, true},
		{"acp error with data", `{"jsonrpc":"2.0","id":"e1","error":{"code":-32601,"message":"Method not found","data":{"k":1}}}`, `"e1"`, "2.0", "", "", "", -32601, "Method not found", true, true, false},
	}
	for _, tc := range valid {
		t.Run(tc.name, func(t *testing.T) {
			m, err := decodeRPCMessage([]byte(tc.line))
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			if (len(m.ID) > 0) != tc.hasID || string(m.ID) != tc.id {
				t.Errorf("id = %q (has %v), want %q", string(m.ID), len(m.ID) > 0, tc.id)
			}
			if m.JSONRPC != tc.jsonrpc {
				t.Errorf("jsonrpc = %q, want %q", m.JSONRPC, tc.jsonrpc)
			}
			if m.Method != tc.method {
				t.Errorf("method = %q, want %q", m.Method, tc.method)
			}
			if string(m.Params) != tc.params {
				t.Errorf("params = %q, want %q", string(m.Params), tc.params)
			}
			if (len(m.Result) > 0) != tc.hasResult || string(m.Result) != tc.result {
				t.Errorf("result = %q (has %v), want %q", string(m.Result), len(m.Result) > 0, tc.result)
			}
			if (m.Error != nil) != tc.hasError {
				t.Fatalf("error = %+v, want present=%v", m.Error, tc.hasError)
			}
			if tc.hasError && (m.Error.Code != tc.errorCode || m.Error.Message != tc.errorMsg) {
				t.Errorf("error = %+v, want code %d message %q", m.Error, tc.errorCode, tc.errorMsg)
			}
		})
	}

	invalid := []string{
		``,
		`[]`,
		`"text"`,
		`123`,
		`null`,
		`not json {"marker":"RAWMARKER123"}`,
		`{"id":1,"result":{}`,
		`{"jsonrpc":"1.0","id":1,"method":"x"}`,
		`{"jsonrpc":2,"id":1,"method":"x"}`,
		`{"id":null,"result":{}}`,
		`{"id":true,"result":{}}`,
		`{"id":false,"result":{}}`,
		`{"id":[1],"result":{}}`,
		`{"id":{"a":1},"result":{}}`,
		`{"method":"x","result":{}}`,
		`{"id":1,"result":{},"error":{"code":1,"message":"x"}}`,
		`{"id":1}`,
		`{}`,
		`{"error":{"code":1,"message":"x"}}`,
		`{"method":"x","error":{"code":1,"message":"x"}}`,
	}
	for _, line := range invalid {
		if m, err := decodeRPCMessage([]byte(line)); err == nil {
			t.Errorf("decode(%q) succeeded: %+v", line, m)
			continue
		} else if !errors.Is(err, errRPCInvalid) {
			t.Errorf("decode(%q) error = %v, want errRPCInvalid", line, err)
		} else if strings.Contains(err.Error(), "RAWMARKER123") {
			t.Errorf("decode(%q) error leaks raw input: %v", line, err)
		}
	}
}

func TestRPCWarmSendCorrelation(t *testing.T) {
	p, cleanups := startRPCTest(t, context.Background(), "echo", nil)

	// Rejected local sends never touch the warm process.
	if err := p.send(context.Background(), make(chan int)); err == nil {
		t.Fatal("encoding a channel succeeded")
	}
	tooBig := rpcMessage{
		ID:     json.RawMessage(`9`),
		Method: "echo",
		Params: json.RawMessage(`"` + strings.Repeat("a", maxLineBytes) + `"`),
	}
	if err := p.send(context.Background(), tooBig); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("oversize send error = %v", err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := p.send(canceled, rpcMessage{ID: json.RawMessage(`10`), Method: "echo", Params: json.RawMessage(`{}`)}); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-canceled send error = %v", err)
	}
	if p.Spent() {
		t.Fatal("local send rejection spent the process")
	}

	for _, tc := range []struct {
		id     string
		params string
	}{
		{`9007199254740993`, `{"n":1}`},
		{`"two"`, `{"n":2}`},
	} {
		rpcSend(t, p, rpcMessage{ID: json.RawMessage(tc.id), Method: "echo", Params: json.RawMessage(tc.params)})
		m := rpcRecv(t, p)
		if string(m.ID) != tc.id {
			t.Errorf("id = %q, want raw %q", string(m.ID), tc.id)
		}
		if string(m.Result) != tc.params {
			t.Errorf("result = %q, want %q", string(m.Result), tc.params)
		}
	}
	if p.Spent() {
		t.Fatal("process spent after normal sends")
	}
	if err := p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := cleanups.Load(); got != 1 {
		t.Fatalf("cleanup ran %d times", got)
	}
}

func TestRPCACPNotificationsAndOrdering(t *testing.T) {
	p, _ := startRPCTest(t, context.Background(), "acp", nil)
	rpcSend(t, p, rpcMessage{
		JSONRPC: "2.0",
		ID:      json.RawMessage(`"req-1"`),
		Method:  "notify",
		Params:  json.RawMessage(`{"x":1}`),
	})
	note := rpcRecv(t, p)
	if note.JSONRPC != "2.0" || note.Method != "notice" || len(note.ID) != 0 || string(note.Params) != `{"x":1}` {
		t.Fatalf("notification = %+v (id %q params %q)", note, string(note.ID), string(note.Params))
	}
	resp := rpcRecv(t, p)
	if resp.JSONRPC != "2.0" || string(resp.ID) != `"req-1"` || string(resp.Result) != `{"ok":true}` {
		t.Fatalf("response = %+v (id %q result %q)", resp, string(resp.ID), string(resp.Result))
	}
}

func TestRPCSerializedWrites(t *testing.T) {
	p, cleanups := startRPCTest(t, context.Background(), "echo", nil)
	const n = 6
	want := make(map[string]string, n)
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		id := fmt.Sprintf(`%d`, i)
		if i%2 == 1 {
			id = fmt.Sprintf(`"id-%d"`, i)
		}
		params := fmt.Sprintf(`{"i":%d,"pad":"%s"}`, i, strings.Repeat(string(rune('a'+i)), 16<<10))
		want[id] = params
		wg.Add(1)
		go func(id, params string) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			msg := rpcMessage{ID: json.RawMessage(id), Method: "echo", Params: json.RawMessage(params)}
			if err := p.send(ctx, msg); err != nil {
				errs <- fmt.Errorf("send %s: %w", id, err)
			}
		}(id, params)
	}
	seen := make(map[string]bool, n)
	for i := 0; i < n; i++ {
		m, err := recvRPCTimeout(t, p, 10*time.Second)
		if err != nil {
			t.Fatalf("recv %d: %v", i, err)
		}
		id := string(m.ID)
		params, ok := want[id]
		if !ok {
			t.Fatalf("unexpected id %q", id)
		}
		if seen[id] {
			t.Fatalf("duplicate response for %q", id)
		}
		if string(m.Result) != params {
			t.Fatalf("response %s corrupted: len %d, want %d", id, len(m.Result), len(params))
		}
		seen[id] = true
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if err := p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := cleanups.Load(); got != 1 {
		t.Fatalf("cleanup ran %d times", got)
	}
}

func TestRPCFinalMessagesBeforeEOF(t *testing.T) {
	t.Run("queued messages survive natural exit", func(t *testing.T) {
		p, cleanups := startRPCTest(t, context.Background(), "finalexit", nil)
		waitRPCDone(t, p, 5*time.Second)
		if !p.Spent() {
			t.Fatal("process not spent after EOF")
		}
		if got := cleanups.Load(); got != 1 {
			t.Fatalf("cleanup ran %d times before Done", got)
		}
		first := rpcRecv(t, p)
		if first.Method != "ready" || len(first.ID) != 0 || string(first.Params) != `{"n":1}` {
			t.Fatalf("first = %+v", first)
		}
		second := rpcRecv(t, p)
		if string(second.ID) != `42` || string(second.Result) != `{"ok":true}` {
			t.Fatalf("second = %+v (id %q)", second, string(second.ID))
		}
		third := rpcRecv(t, p)
		if string(third.ID) != `"r-1"` || string(third.Result) != `{"done":true}` {
			t.Fatalf("third = %+v (id %q)", third, string(third.ID))
		}
		_, err := recvRPCTimeout(t, p, time.Second)
		if !errors.Is(err, errRPCClosed) {
			t.Fatalf("final recv error = %v, want errRPCClosed", err)
		}
		if err := p.Close(); err != nil {
			t.Fatalf("Close after clean exit: %v", err)
		}
		if got := cleanups.Load(); got != 1 {
			t.Fatalf("cleanup ran %d times", got)
		}
	})

	t.Run("queue backpressure delivers all final messages", func(t *testing.T) {
		for _, scenario := range []string{"manyexit", "manyexitdelayed"} {
			t.Run(scenario, func(t *testing.T) {
				p, cleanups := startRPCTest(t, context.Background(), scenario, nil)
				for i := 0; i < 8; i++ {
					m, err := recvRPCTimeout(t, p, 10*time.Second)
					if err != nil {
						t.Fatalf("recv %d: %v", i, err)
					}
					if string(m.ID) != strconv.Itoa(i) || string(m.Result) != fmt.Sprintf(`{"i":%d}`, i) {
						t.Fatalf("message %d = id %q result %q", i, string(m.ID), string(m.Result))
					}
				}
				waitRPCDone(t, p, 5*time.Second)
				_, err := recvRPCTimeout(t, p, time.Second)
				if !errors.Is(err, errRPCClosed) {
					t.Fatalf("final recv error = %v, want errRPCClosed", err)
				}
				if got := cleanups.Load(); got != 1 {
					t.Fatalf("cleanup ran %d times", got)
				}
			})
		}
	})

	t.Run("unterminated final line at EOF", func(t *testing.T) {
		p, _ := startRPCTest(t, context.Background(), "finalnonewline", nil)
		m := rpcRecv(t, p)
		if string(m.ID) != `7` || string(m.Result) != `{"ok":true}` {
			t.Fatalf("message = %+v (id %q result %q)", m, string(m.ID), string(m.Result))
		}
		_, err := recvRPCTimeout(t, p, 2*time.Second)
		if !errors.Is(err, errRPCClosed) {
			t.Fatalf("final recv error = %v, want errRPCClosed", err)
		}
		waitRPCDone(t, p, 5*time.Second)
	})

	t.Run("truncated line at EOF fails closed", func(t *testing.T) {
		p, cleanups := startRPCTest(t, context.Background(), "truncated", nil)
		_, err := recvRPCTimeout(t, p, 5*time.Second)
		if !errors.Is(err, errRPCClosed) || !errors.Is(err, errRPCInvalid) {
			t.Fatalf("recv error = %v, want ErrClosed+errRPCInvalid", err)
		}
		if strings.Contains(err.Error(), `"result"`) {
			t.Fatalf("error leaks raw partial JSON: %v", err)
		}
		waitRPCDone(t, p, 5*time.Second)
		if got := cleanups.Load(); got != 1 {
			t.Fatalf("cleanup ran %d times", got)
		}
	})
}

func TestRPCStdoutClosedWhileAlive(t *testing.T) {
	p, cleanups := startRPCTest(t, context.Background(), "closeout", nil)
	m := rpcRecv(t, p)
	if string(m.ID) != `11` || string(m.Result) != `{"final":true}` {
		t.Fatalf("final message = %+v (id %q result %q)", m, string(m.ID), string(m.Result))
	}
	start := time.Now()
	_, err := recvRPCTimeout(t, p, 3*time.Second)
	if !errors.Is(err, errRPCClosed) || !errors.Is(err, ErrClosed) || !errors.Is(err, errRPCStdoutClosed) {
		t.Fatalf("recv error = %v, want ErrClosed+errRPCClosed wrapping errRPCStdoutClosed", err)
	}
	if !p.Spent() {
		t.Fatal("stdout EOF did not spend the process")
	}
	waitRPCDone(t, p, defaultShutdownTimeout+3*time.Second)
	if elapsed := time.Since(start); elapsed > rpcEOFExitGrace+2*time.Second {
		t.Fatalf("stdout-closed process was not reaped boundedly: %v", elapsed)
	}
	if got := cleanups.Load(); got != 1 {
		t.Fatalf("cleanup ran %d times", got)
	}
	waitRPCPIDDead(t, p.cmd.Process.Pid, 5*time.Second)
}

func TestRPCStdoutClosedThenNaturalExit(t *testing.T) {
	p, cleanups := startRPCTest(t, context.Background(), "closeoutexit", nil)
	m := rpcRecv(t, p)
	if string(m.ID) != `12` || string(m.Result) != `{"final":true}` {
		t.Fatalf("final message = %+v (id %q result %q)", m, string(m.ID), string(m.Result))
	}
	_, err := recvRPCTimeout(t, p, 5*time.Second)
	if !errors.Is(err, errRPCClosed) || !strings.Contains(err.Error(), "exit status 7") {
		t.Fatalf("recv error = %v, want ErrClosed with genuine exit status 7", err)
	}
	if errors.Is(err, errRPCStdoutClosed) {
		t.Fatalf("natural exit was misreported as stdout closed: %v", err)
	}
	waitRPCDone(t, p, 5*time.Second)
	if got := cleanups.Load(); got != 1 {
		t.Fatalf("cleanup ran %d times", got)
	}
}

func TestRPCNaturalExitErrorStatus(t *testing.T) {
	p, cleanups := startRPCTest(t, context.Background(), "exitnonzero", nil)
	m := rpcRecv(t, p)
	if string(m.ID) != `1` || string(m.Result) != `{"ok":true}` {
		t.Fatalf("message = %+v", m)
	}
	_, err := recvRPCTimeout(t, p, 5*time.Second)
	if !errors.Is(err, errRPCClosed) || !strings.Contains(err.Error(), "exit status 7") {
		t.Fatalf("recv error = %v, want ErrClosed with exit status 7", err)
	}
	waitRPCDone(t, p, 5*time.Second)
	if err := p.Close(); err == nil || !strings.Contains(err.Error(), "exit status 7") {
		t.Fatalf("Close error = %v, want exit status 7", err)
	}
	if got := cleanups.Load(); got != 1 {
		t.Fatalf("cleanup ran %d times", got)
	}
}

func TestRPCNaturalExitStragglerCleanup(t *testing.T) {
	pidfile := filepath.Join(t.TempDir(), "straggler.pid")
	p, cleanups := startRPCTest(t, context.Background(), "straggler", func(l *rpcLaunch) {
		l.env = append(l.env, rpcPidfileEnv+"="+pidfile)
	})
	var stragglerPID int
	t.Cleanup(func() { rpcKillOwnedPID(pidfile) })

	m := rpcRecv(t, p)
	if m.Method != "straggler" {
		t.Fatalf("notification = %+v", m)
	}
	var params struct {
		PID int `json:"pid"`
	}
	if err := json.Unmarshal(m.Params, &params); err != nil || params.PID <= 0 {
		t.Fatalf("params = %q (%v)", string(m.Params), err)
	}
	stragglerPID = params.PID
	if stragglerPID == p.cmd.Process.Pid {
		t.Fatal("straggler reported the leader pid")
	}
	start := time.Now()
	waitRPCDone(t, p, drainTimeout)
	if elapsed := time.Since(start); elapsed >= drainTimeout {
		t.Fatalf("Done waited for the drain timeout (%v): straggler was not killed", elapsed)
	}
	if got := cleanups.Load(); got != 1 {
		t.Fatalf("cleanup ran %d times", got)
	}
	waitRPCPIDDead(t, stragglerPID, 5*time.Second)
}

func TestRPCQueueFullClose(t *testing.T) {
	p, cleanups := startRPCTest(t, context.Background(), "manyexit", nil)
	// Let the child fill the bounded queue and exit without a consumer.
	time.Sleep(200 * time.Millisecond)
	start := time.Now()
	if err := p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if elapsed := time.Since(start); elapsed > defaultShutdownTimeout+3*time.Second {
		t.Fatalf("Close was not bounded: %v", elapsed)
	}
	select {
	case <-p.Done():
	default:
		t.Fatal("Done not closed after Close")
	}
	if !p.Spent() {
		t.Fatal("process not spent after Close")
	}
	if got := cleanups.Load(); got != 1 {
		t.Fatalf("cleanup ran %d times", got)
	}
	got := 0
	for {
		m, err := recvRPCTimeout(t, p, time.Second)
		if err != nil {
			if !errors.Is(err, errRPCClosed) {
				t.Fatalf("drain recv error = %v, want errRPCClosed", err)
			}
			break
		}
		if string(m.ID) != strconv.Itoa(got) {
			t.Fatalf("queued message %d id = %q", got, string(m.ID))
		}
		got++
		if got > 8 {
			t.Fatal("received more messages than the child wrote")
		}
	}
	if got < inboundBuffer {
		t.Fatalf("only %d queued messages survived Close, want at least %d", got, inboundBuffer)
	}
	if err := p.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if got := cleanups.Load(); got != 1 {
		t.Fatalf("cleanup ran %d times after second Close", got)
	}
}

func TestRPCBlockedSendCancellation(t *testing.T) {
	p, cleanups := startRPCTest(t, context.Background(), "sleeper", nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	msg := rpcMessage{
		ID:     json.RawMessage(`1`),
		Method: "echo",
		Params: json.RawMessage(`"` + strings.Repeat("a", 512<<10) + `"`),
	}
	errCh := make(chan error, 1)
	go func() { errCh <- p.send(ctx, msg) }()
	deadline := time.Now().Add(5 * time.Second)
	for len(p.writeSem) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("send never acquired the write lock")
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond) // let the write block on the full pipe
	cancel()
	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("send error = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("blocked send did not return after cancellation")
	}
	if !p.Spent() {
		t.Fatal("canceled blocked write did not spend the process")
	}
	waitRPCDone(t, p, 5*time.Second)
	if got := cleanups.Load(); got != 1 {
		t.Fatalf("cleanup ran %d times", got)
	}
	waitRPCPIDDead(t, p.cmd.Process.Pid, 5*time.Second)
	_, err := recvRPCTimeout(t, p, time.Second)
	if !errors.Is(err, errRPCClosed) || !errors.Is(err, context.Canceled) {
		t.Fatalf("recv error = %v, want ErrClosed wrapping context.Canceled", err)
	}
}

func TestRPCSendCancelWaiterDoesNotWrite(t *testing.T) {
	p, cleanups := startRPCTest(t, context.Background(), "echo", nil)
	p.writeSem <- struct{}{} // hold the write lock so the next send waits
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- p.send(ctx, rpcMessage{
			ID:     json.RawMessage(`77`),
			Method: "echo",
			Params: json.RawMessage(`{"queued":true}`),
		})
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	<-p.writeSem
	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("send error = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("send waiter did not return")
	}
	if p.Spent() {
		t.Fatal("canceled waiter spent the process")
	}
	rpcSend(t, p, rpcMessage{ID: json.RawMessage(`78`), Method: "echo", Params: json.RawMessage(`{}`)})
	m := rpcRecv(t, p)
	if string(m.ID) != `78` {
		t.Fatalf("received id %q; a canceled waiter wrote a frame", string(m.ID))
	}
	if err := p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := cleanups.Load(); got != 1 {
		t.Fatalf("cleanup ran %d times", got)
	}
}

func TestRPCBlockedRecvCancelKeepsProcess(t *testing.T) {
	p, cleanups := startRPCTest(t, context.Background(), "echo", nil)
	ctx, cancel := context.WithCancel(context.Background())
	type result struct {
		m   rpcMessage
		err error
	}
	ch := make(chan result, 1)
	go func() {
		m, err := p.recv(ctx)
		ch <- result{m, err}
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case r := <-ch:
		if !errors.Is(r.err, context.Canceled) {
			t.Fatalf("recv error = %v, want context.Canceled", r.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("recv did not return after cancellation")
	}
	if p.Spent() {
		t.Fatal("canceling recv spent the process")
	}
	pre, preCancel := context.WithCancel(context.Background())
	preCancel()
	if _, err := p.recv(pre); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-canceled recv error = %v", err)
	}
	if p.Spent() {
		t.Fatal("pre-canceled recv spent the process")
	}
	rpcSend(t, p, rpcMessage{ID: json.RawMessage(`5`), Method: "echo", Params: json.RawMessage(`{"after":true}`)})
	m := rpcRecv(t, p)
	if string(m.ID) != `5` || string(m.Result) != `{"after":true}` {
		t.Fatalf("response after canceled recv = %+v (id %q)", m, string(m.ID))
	}
	if err := p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := cleanups.Load(); got != 1 {
		t.Fatalf("cleanup ran %d times", got)
	}
}

func TestRPCRecvCancelPriority(t *testing.T) {
	p, _ := startRPCTest(t, context.Background(), "four", nil)
	waitRPCDone(t, p, 5*time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for i := 0; i < 4; i++ {
		if m, err := p.recv(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("recv %d with canceled ctx = %+v, %v; want context.Canceled", i, m, err)
		}
	}
	for i := 0; i < 4; i++ {
		m := rpcRecv(t, p)
		if string(m.ID) != strconv.Itoa(i) || string(m.Result) != fmt.Sprintf(`{"i":%d}`, i) {
			t.Fatalf("queued message %d = %+v (id %q result %q)", i, m, string(m.ID), string(m.Result))
		}
	}
	_, err := recvRPCTimeout(t, p, time.Second)
	if !errors.Is(err, errRPCClosed) || !errors.Is(err, ErrClosed) {
		t.Fatalf("final recv error = %v, want ErrClosed+errRPCClosed", err)
	}
}

func TestRPCLifetimeCancellation(t *testing.T) {
	life, cancelLife := context.WithCancel(context.Background())
	defer cancelLife()
	p, cleanups := startRPCTest(t, life, "echo", nil)
	// Turn contexts are separate from the process lifetime.
	turnCtx, cancelTurn := context.WithTimeout(context.Background(), 5*time.Second)
	if err := p.send(turnCtx, rpcMessage{ID: json.RawMessage(`1`), Method: "echo", Params: json.RawMessage(`{"turn":1}`)}); err != nil {
		cancelTurn()
		t.Fatalf("send: %v", err)
	}
	cancelTurn()
	turnRecv, cancelRecv := context.WithTimeout(context.Background(), 5*time.Second)
	m, err := p.recv(turnRecv)
	cancelRecv()
	if err != nil || string(m.ID) != `1` {
		t.Fatalf("recv = %+v, %v", m, err)
	}
	if p.Spent() {
		t.Fatal("turn context cancellation spent the process")
	}
	cancelLife()
	waitRPCDone(t, p, 5*time.Second)
	if !p.Spent() {
		t.Fatal("lifetime cancellation did not spend the process")
	}
	if got := cleanups.Load(); got != 1 {
		t.Fatalf("cleanup ran %d times", got)
	}
	waitRPCPIDDead(t, p.cmd.Process.Pid, 5*time.Second)
	_, err = recvRPCTimeout(t, p, time.Second)
	if !errors.Is(err, errRPCClosed) || !errors.Is(err, context.Canceled) {
		t.Fatalf("recv error = %v, want ErrClosed wrapping context.Canceled", err)
	}
}

func TestRPCCloseIdempotent(t *testing.T) {
	t.Run("sequential", func(t *testing.T) {
		p, cleanups := startRPCTest(t, context.Background(), "echo", nil)
		rpcSend(t, p, rpcMessage{ID: json.RawMessage(`1`), Method: "echo", Params: json.RawMessage(`{}`)})
		if m := rpcRecv(t, p); string(m.ID) != `1` {
			t.Fatalf("warm recv id = %q", string(m.ID))
		}
		if err := p.Close(); err != nil {
			t.Fatalf("first Close: %v", err)
		}
		if err := p.Close(); err != nil {
			t.Fatalf("second Close: %v", err)
		}
		if got := cleanups.Load(); got != 1 {
			t.Fatalf("cleanup ran %d times", got)
		}
		if !p.Spent() {
			t.Fatal("not spent after Close")
		}
		select {
		case <-p.Done():
		default:
			t.Fatal("Done not closed after Close")
		}
		if err := p.send(context.Background(), rpcMessage{ID: json.RawMessage(`2`), Method: "echo"}); !errors.Is(err, errRPCClosed) || !errors.Is(err, ErrClosed) {
			t.Fatalf("send after Close error = %v", err)
		}
		if _, err := p.recv(context.Background()); !errors.Is(err, errRPCClosed) || !errors.Is(err, ErrClosed) {
			t.Fatalf("recv after Close error = %v", err)
		}
	})

	t.Run("concurrent", func(t *testing.T) {
		p, cleanups := startRPCTest(t, context.Background(), "echo", nil)
		var wg sync.WaitGroup
		errs := make(chan error, 2)
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs <- p.Close()
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Errorf("Close: %v", err)
			}
		}
		if got := cleanups.Load(); got != 1 {
			t.Fatalf("cleanup ran %d times", got)
		}
		waitRPCDone(t, p, 5*time.Second)
	})

	t.Run("stubborn process", func(t *testing.T) {
		p, cleanups := startRPCTest(t, context.Background(), "sleeper", nil)
		pid := p.cmd.Process.Pid
		start := time.Now()
		if err := p.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		elapsed := time.Since(start)
		if elapsed < defaultShutdownTimeout {
			t.Fatalf("Close returned after %v, before the %v grace period", elapsed, defaultShutdownTimeout)
		}
		if elapsed > defaultShutdownTimeout+3*time.Second {
			t.Fatalf("Close was not bounded: %v", elapsed)
		}
		if got := cleanups.Load(); got != 1 {
			t.Fatalf("cleanup ran %d times", got)
		}
		waitRPCPIDDead(t, pid, 5*time.Second)
		if err := p.Close(); err != nil {
			t.Fatalf("second Close: %v", err)
		}
	})
}

func TestRPCMalformedStdoutSanitized(t *testing.T) {
	proxy := "http://user:pass@proxy.invalid"
	p, cleanups := startRPCTest(t, context.Background(), "errorline", func(l *rpcLaunch) {
		l.env = append(l.env, "HTTPS_PROXY="+proxy)
	})
	_, err := recvRPCTimeout(t, p, 5*time.Second)
	if err == nil {
		t.Fatal("malformed stdout did not fail the process")
	}
	if !errors.Is(err, errRPCClosed) || !errors.Is(err, errRPCInvalid) {
		t.Fatalf("recv error = %v, want ErrClosed wrapping errRPCInvalid", err)
	}
	msg := err.Error()
	for _, secret := range []string{
		"RAWMARKER123", rpcTestSecret, "pass@", proxy, "abc123456", "sk-ant-abcdef",
		"UNRECOGNIZED-TOKEN-998877", "arbitrary stderr payload", "not json",
	} {
		if strings.Contains(msg, secret) {
			t.Errorf("error leaks %q: %s", secret, msg)
		}
	}
	if !strings.Contains(msg, "invalid JSON-RPC") || len(msg) > 200 {
		t.Errorf("error is not a generic structured cause: %s", msg)
	}
	if !p.Spent() {
		t.Fatal("malformed stdout did not spend the process")
	}
	waitRPCDone(t, p, 5*time.Second)
	if got := cleanups.Load(); got != 1 {
		t.Fatalf("cleanup ran %d times", got)
	}
	waitRPCPIDDead(t, p.cmd.Process.Pid, 5*time.Second)
}

func TestRPCOversizedStdoutSanitized(t *testing.T) {
	p, cleanups := startRPCTest(t, context.Background(), "oversizeline", nil)
	_, err := recvRPCTimeout(t, p, 15*time.Second)
	if err == nil {
		t.Fatal("oversized stdout did not fail the process")
	}
	if !errors.Is(err, errRPCClosed) || !errors.Is(err, errRPCOversize) {
		t.Fatalf("recv error = %v, want ErrClosed wrapping errRPCOversize", err)
	}
	if msg := err.Error(); len(msg) > 512 || strings.Contains(msg, strings.Repeat("a", 64)) {
		t.Fatalf("oversized error leaks payload: %s", msg)
	}
	if !p.Spent() {
		t.Fatal("oversized stdout did not spend the process")
	}
	waitRPCDone(t, p, 5*time.Second)
	if got := cleanups.Load(); got != 1 {
		t.Fatalf("cleanup ran %d times", got)
	}
	waitRPCPIDDead(t, p.cmd.Process.Pid, 5*time.Second)
}

func TestRPCForbiddenToolFailsImmediately(t *testing.T) {
	p, cleanups := startRPCTest(t, context.Background(), "forbidden", nil)
	m := rpcRecv(t, p)
	if m.Method != "item/tool" {
		t.Fatalf("first message = %+v", m)
	}
	start := time.Now()
	p.fail(errors.New("the agent used a forbidden tool: shell"))
	if !p.Spent() {
		t.Fatal("fail did not spend the process")
	}
	waitRPCDone(t, p, 2*time.Second)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("fail/reap took %v", elapsed)
	}
	if got := cleanups.Load(); got != 1 {
		t.Fatalf("cleanup ran %d times", got)
	}
	waitRPCPIDDead(t, p.cmd.Process.Pid, 5*time.Second)
	_, err := recvRPCTimeout(t, p, time.Second)
	if !errors.Is(err, errRPCClosed) || !strings.Contains(err.Error(), "forbidden tool") {
		t.Fatalf("recv error = %v, want ErrClosed with forbidden tool cause", err)
	}
	if err := p.Close(); err != nil {
		t.Fatalf("Close after fail: %v", err)
	}
	if got := cleanups.Load(); got != 1 {
		t.Fatalf("cleanup ran %d times after Close", got)
	}
}

func TestRPCBadRawIDFailsClosed(t *testing.T) {
	p, cleanups := startRPCTest(t, context.Background(), "badid", nil)
	_, err := recvRPCTimeout(t, p, 5*time.Second)
	if !errors.Is(err, errRPCClosed) || !errors.Is(err, errRPCInvalid) {
		t.Fatalf("recv error = %v, want ErrClosed wrapping errRPCInvalid", err)
	}
	if msg := err.Error(); strings.Contains(msg, "RAWMARKER123") || strings.Contains(msg, `"bad"`) {
		t.Fatalf("error leaks raw id JSON: %s", msg)
	}
	waitRPCDone(t, p, 5*time.Second)
	if got := cleanups.Load(); got != 1 {
		t.Fatalf("cleanup ran %d times", got)
	}
	waitRPCPIDDead(t, p.cmd.Process.Pid, 5*time.Second)
}

func TestRPCClosedErrorMatchesSentinels(t *testing.T) {
	for _, err := range []*rpcClosedError{{}, {cause: context.Canceled}} {
		if !errors.Is(err, ErrClosed) {
			t.Errorf("rpcClosedError does not match ErrClosed: %v", err)
		}
		if !errors.Is(err, errRPCClosed) {
			t.Errorf("rpcClosedError does not match errRPCClosed: %v", err)
		}
	}
}

func TestRPCNoSignalAfterReap(t *testing.T) {
	p, cleanups := startRPCTest(t, context.Background(), "finalexit", nil)
	waitRPCDone(t, p, 5*time.Second)
	if got := cleanups.Load(); got != 1 {
		t.Fatalf("cleanup ran %d times", got)
	}

	decoy := exec.Command("sleep", "30")
	decoy.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := decoy.Start(); err != nil {
		t.Fatal(err)
	}
	decoyPID := decoy.Process.Pid
	pidfd, err := unix.PidfdOpen(decoyPID, 0)
	if err != nil {
		_ = decoy.Process.Kill()
		_ = decoy.Wait()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		unix.Close(pidfd)
		_ = decoy.Process.Kill()
		_ = decoy.Wait()
	})

	// Pretend the reaped leader's pid was reused by the decoy's process group: signals after
	// the reap must never target it. A pidfd poll sees exit even when the decoy is a zombie,
	// unlike kill(pid, 0).
	p.cmd.Process.Pid = decoyPID
	p.kill()
	if !rpcPidfdAlive(pidfd, 200*time.Millisecond) {
		t.Fatal("post-reap kill signalled a reused pid: decoy exited")
	}
	if st, err := rpcProcState(decoyPID); err != nil || st == "Z" || st == "X" {
		t.Fatalf("decoy is not live after post-reap kill: state %q, %v", st, err)
	}
}

func TestRPCGroupKillFailurePropagates(t *testing.T) {
	for _, tc := range []struct {
		name       string
		afterFirst error
	}{
		{"persistent EPERM", syscall.EPERM},
		{"first EPERM then ESRCH", syscall.ESRCH},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cleanups atomic.Int32
			var kills atomic.Int32
			launch := rpcTestLaunch(t, "sleeper", &cleanups)
			p, err := startRPCProcessWithKill(context.Background(), launch, func(pid int) error {
				if kills.Add(1) == 1 {
					return syscall.EPERM
				}
				return tc.afterFirst
			})
			if err != nil {
				t.Fatalf("start: %v", err)
			}
			pidfd := -1
			t.Cleanup(func() {
				// Even when a broken fallback leaves the sleeper alive, cleanup uses only the owned
				// pidfd handle, never the numeric pid.
				if pidfd >= 0 {
					_ = unix.PidfdSendSignal(pidfd, unix.SIGKILL, nil, 0)
					unix.Close(pidfd)
				} else {
					_ = p.cmd.Process.Kill()
				}
				_ = p.Close()
			})
			pidfd, err = unix.PidfdOpen(p.cmd.Process.Pid, 0)
			if err != nil {
				t.Fatalf("open leader pidfd: %v", err)
			}

			// The sleeper ignores stdin EOF, so only the direct leader fallback can reap it promptly.
			p.kill()
			waitRPCDone(t, p, 2*time.Second)
			if rpcPidfdAlive(pidfd, 100*time.Millisecond) {
				t.Fatal("leader is still running after Done reported it reaped")
			}
			if got := cleanups.Load(); got != 1 {
				t.Fatalf("cleanup ran %d times", got)
			}
			if got := kills.Load(); got < 2 {
				t.Fatalf("fake group kill called %d times, want both kill() and waitLoop straggler paths", got)
			}
			_, err = recvRPCTimeout(t, p, time.Second)
			if !errors.Is(err, ErrClosed) || !errors.Is(err, errRPCClosed) {
				t.Fatalf("recv error = %v, want ErrClosed+errRPCClosed", err)
			}
			var ke *tools.GroupKillError
			if !errors.As(err, &ke) || !errors.Is(err, syscall.EPERM) {
				t.Fatalf("recv error = %v, want *tools.GroupKillError wrapping EPERM", err)
			}
			if !strings.Contains(err.Error(), "signal agent process group") || !strings.Contains(err.Error(), "operation not permitted") {
				t.Fatalf("recv error does not preserve the original group-signal cause: %v", err)
			}
			closeErr := p.Close()
			if closeErr == nil || !errors.As(closeErr, &ke) || !errors.Is(closeErr, syscall.EPERM) ||
				!strings.Contains(closeErr.Error(), "operation not permitted") {
				t.Fatalf("Close error = %v, want *tools.GroupKillError preserving EPERM", closeErr)
			}

			afterReap := kills.Load()
			p.kill()
			if got := kills.Load(); got != afterReap {
				t.Fatalf("post-reap kill signalled the numeric group id: calls %d, want %d", got, afterReap)
			}
		})
	}
}

func TestRPCStartupFailureCleanup(t *testing.T) {
	baseEnv := func() []string { return []string{"PATH=" + os.Getenv("PATH")} }
	t.Run("missing executable", func(t *testing.T) {
		var cleanups atomic.Int32
		launch := rpcLaunch{
			exe:     filepath.Join(t.TempDir(), "missing"),
			env:     baseEnv(),
			cwd:     t.TempDir(),
			cleanup: func() error { cleanups.Add(1); return nil },
		}
		p, err := startRPCProcess(context.Background(), launch)
		if err == nil || p != nil {
			if p != nil {
				_ = p.Close()
			}
			t.Fatalf("start = %v, %v; want failure", p, err)
		}
		if got := cleanups.Load(); got != 1 {
			t.Fatalf("cleanup ran %d times", got)
		}
	})

	t.Run("empty executable", func(t *testing.T) {
		var cleanups atomic.Int32
		launch := rpcLaunch{
			env:     baseEnv(),
			cwd:     t.TempDir(),
			cleanup: func() error { cleanups.Add(1); return nil },
		}
		p, err := startRPCProcess(context.Background(), launch)
		if err == nil || p != nil {
			if p != nil {
				_ = p.Close()
			}
			t.Fatalf("start = %v, %v; want failure", p, err)
		}
		if got := cleanups.Load(); got != 1 {
			t.Fatalf("cleanup ran %d times", got)
		}
	})

	t.Run("missing environment", func(t *testing.T) {
		var cleanups atomic.Int32
		launch := rpcTestLaunch(t, "echo", &cleanups)
		launch.env = nil
		p, err := startRPCProcess(context.Background(), launch)
		if err == nil || p != nil || !strings.Contains(err.Error(), "environment") {
			if p != nil {
				_ = p.Close()
			}
			t.Fatalf("start = %v, %v; want missing environment failure", p, err)
		}
		if got := cleanups.Load(); got != 1 {
			t.Fatalf("cleanup ran %d times", got)
		}
	})

	t.Run("missing working directory", func(t *testing.T) {
		var cleanups atomic.Int32
		launch := rpcTestLaunch(t, "echo", &cleanups)
		launch.cwd = ""
		p, err := startRPCProcess(context.Background(), launch)
		if err == nil || p != nil || !strings.Contains(err.Error(), "working directory") {
			if p != nil {
				_ = p.Close()
			}
			t.Fatalf("start = %v, %v; want missing working directory failure", p, err)
		}
		if got := cleanups.Load(); got != 1 {
			t.Fatalf("cleanup ran %d times", got)
		}
	})

	t.Run("bad working directory", func(t *testing.T) {
		var cleanups atomic.Int32
		launch := rpcTestLaunch(t, "echo", &cleanups)
		launch.cwd = filepath.Join(t.TempDir(), "missing")
		p, err := startRPCProcess(context.Background(), launch)
		if err == nil || p != nil {
			if p != nil {
				_ = p.Close()
			}
			t.Fatalf("start = %v, %v; want failure", p, err)
		}
		if got := cleanups.Load(); got != 1 {
			t.Fatalf("cleanup ran %d times", got)
		}
	})

	t.Run("canceled lifetime context", func(t *testing.T) {
		var cleanups atomic.Int32
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		launch := rpcTestLaunch(t, "echo", &cleanups)
		p, err := startRPCProcess(ctx, launch)
		if p != nil || !errors.Is(err, context.Canceled) {
			if p != nil {
				_ = p.Close()
			}
			t.Fatalf("start = %v, %v; want context.Canceled", p, err)
		}
		if got := cleanups.Load(); got != 1 {
			t.Fatalf("cleanup ran %d times", got)
		}
	})

	t.Run("cleanup error is joined", func(t *testing.T) {
		var cleanups atomic.Int32
		launch := rpcLaunch{
			exe: filepath.Join(t.TempDir(), "missing"),
			env: baseEnv(),
			cwd: t.TempDir(),
			cleanup: func() error {
				cleanups.Add(1)
				return errors.New("cleanup boom")
			},
		}
		p, err := startRPCProcess(context.Background(), launch)
		if p != nil || err == nil {
			if p != nil {
				_ = p.Close()
			}
			t.Fatalf("start = %v, %v; want failure", p, err)
		}
		if !strings.Contains(err.Error(), "cleanup boom") {
			t.Fatalf("error = %v, want cleanup error joined", err)
		}
		if got := cleanups.Load(); got != 1 {
			t.Fatalf("cleanup ran %d times", got)
		}
	})
}
