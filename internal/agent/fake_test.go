package agent

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The fake claude is this test binary re-executed through writeFakeAgent: a tiny shell script
// on POSIX, a renamed copy with a sidecar on Windows, either of which bakes in the scenario (the
// session sanitizes the environment, so the scenario cannot travel in it). It
// speaks just enough stream-json to exercise the session, never touches the network and never
// reads real credentials.

const (
	fakeScenarioEnv    = "FAZAI_FAKE_CLAUDE"
	fakeRecordEnv      = "FAZAI_FAKE_REC"
	fakeInputRecordEnv = "FAZAI_FAKE_INPUT_REC"
	fakeImagePayload   = "claude-image-payload-should-never-leak"
	// fakeIdleEnv makes the test binary a bounded idle process, whatever else is set: the
	// stand-in for a child an agent leaves behind where there is no sleep program (Windows).
	fakeIdleEnv = "FAZAI_FAKE_IDLE"
)

func TestMain(m *testing.M) {
	// Checked before any sidecar: an idle child started from a fake agent's executable must not
	// become that fake again.
	if os.Getenv(fakeIdleEnv) == "1" {
		time.Sleep(30 * time.Second)
		os.Exit(0)
	}
	// A fake agent started as its own executable (Windows) finds its settings in a sidecar; it
	// must be applied before any fake checks the environment for its scenario.
	loadFakeSidecar()
	maybeRunFakeCodex()
	// An RPC fake started through a shim carries no -test.run flag to reach
	// TestRPCProcessChild, so it is dispatched here, like every other RPC fake.
	if sc := os.Getenv(rpcFakeEnv); sc != "" {
		runRPCChild(sc)
		os.Exit(0)
	}
	if sc := os.Getenv(fakeScenarioEnv); sc != "" {
		runFakeClaude(sc)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// fakeRecord is what the fake saw at startup.
type fakeRecord struct {
	PID     int
	Args    []string
	Cwd     string
	Env     []string
	DirList []string
}

func fakeEmit(v map[string]any) {
	b, _ := json.Marshal(v)
	os.Stdout.Write(append(b, '\n'))
}

var fakePerm = "default"

func fakeInit(tools []string, servers []string, status, apiSource string) {
	ss := []map[string]string{}
	for _, s := range servers {
		ss = append(ss, map[string]string{"name": s, "status": status})
	}
	fakeEmit(map[string]any{
		"type": "system", "subtype": "init", "session_id": fmt.Sprintf("sess-%d", os.Getpid()),
		"model": "fake-model", "tools": tools, "mcp_servers": ss,
		"permissionMode": fakePerm, "apiKeySource": apiSource,
	})
}

func fakeResult(isError bool, text string) {
	fakeEmit(map[string]any{
		"type": "result", "subtype": "success", "is_error": isError, "result": text,
		"duration_ms": 12, "duration_api_ms": 10, "num_turns": 1,
		"session_id": fmt.Sprintf("sess-%d", os.Getpid()), "total_cost_usd": 0.01,
		"usage": map[string]any{"input_tokens": 1, "cache_creation_input_tokens": 2, "cache_read_input_tokens": 3, "output_tokens": 4},
	})
}

func fakeStreamText(id string, parts ...string) {
	fakeEmit(map[string]any{"type": "stream_event", "event": map[string]any{"type": "message_start", "message": map[string]any{"id": id}}})
	for _, p := range parts {
		fakeEmit(map[string]any{"type": "stream_event", "event": map[string]any{
			"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": p},
		}})
	}
}

func fakeAssistant(id string, blocks ...map[string]any) {
	fakeEmit(map[string]any{"type": "assistant", "message": map[string]any{"id": id, "role": "assistant", "content": blocks}, "parent_tool_use_id": nil})
}

func fakeText(s string) map[string]any { return map[string]any{"type": "text", "text": s} }

func fakeTool(id, name string) map[string]any {
	return map[string]any{"type": "tool_use", "id": id, "name": name, "input": map[string]any{"x": 1}}
}

var fakeTools = []string{"mcp__fazai__screenshot", "mcp__fazai__click"}

func fakeRecordUserInput(m map[string]any) {
	path := os.Getenv(fakeInputRecordEnv)
	if path == "" {
		return
	}
	b, err := json.Marshal(m)
	if err != nil {
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_, _ = f.Write(append(b, '\n'))
	_ = f.Close()
}

func fakeBasicAnswer(id string) {
	fakeStreamText(id, "Hello ", "world")
	fakeAssistant(id, fakeText("Hello world!"))
	fakeResult(false, "")
}

func runFakeClaude(scenario string) {
	if rec := os.Getenv(fakeRecordEnv); rec != "" {
		cwd, _ := os.Getwd()
		var list []string
		if ents, err := os.ReadDir("."); err == nil {
			for _, e := range ents {
				list = append(list, e.Name())
			}
		}
		var env []string
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(kv, "FAZAI_FAKE_") {
				env = append(env, kv)
			}
		}
		b, _ := json.Marshal(fakeRecord{PID: os.Getpid(), Args: os.Args[1:], Cwd: cwd, Env: env, DirList: list})
		os.WriteFile(rec, b, 0o600)
	}
	if scenario == "flood" {
		// A full stderr pipe must never stall the session.
		chunk := strings.Repeat("e", 1023) + "\n"
		for i := 0; i < 1024; i++ {
			os.Stderr.WriteString(chunk)
		}
	}

	if scenario == "mcpchild" {
		// Stands in for the MCP proxy Claude starts: it must not outlive the session.
		child := idleChildCommand()
		if err := child.Start(); err != nil {
			os.Exit(2)
		}
		if err := os.WriteFile(os.Getenv(fakeRecordEnv)+".child", []byte(strconv.Itoa(child.Process.Pid)), 0o600); err != nil {
			// An unrecorded child could not be checked or cleaned up by the test: end it now.
			_ = child.Process.Kill()
			_ = child.Wait()
			os.Exit(2)
		}
	}

	if scenario == "sleeper" {
		// Never reads stdin: writes eventually block and only a kill ends it.
		time.Sleep(2 * time.Minute)
		return
	}

	tools, servers := fakeTools, []string{"fazai"}
	status, apiSource := "connected", "none"
	switch scenario {
	case "noserver":
		servers = nil
	case "twofazai":
		servers = []string{"fazai", "fazai"}
	case "pending":
		status = "pending"
	case "apikey":
		apiSource = "ANTHROPIC_API_KEY"
	case "nomode":
		fakePerm = ""
	case "builtin":
		tools = []string{"mcp__fazai__screenshot", "Bash"}
	case "notools":
		tools = []string{}
	case "othermcp":
		servers = []string{"fazai", "evil"}
	}

	in := bufio.NewReaderSize(os.Stdin, 1<<20)
	readLine := func() (map[string]any, bool) {
		for {
			line, err := in.ReadBytes('\n')
			if len(line) > 0 {
				var m map[string]any
				if json.Unmarshal(line, &m) == nil {
					return m, true
				}
			}
			if err != nil {
				return nil, false
			}
		}
	}
	userText := func(m map[string]any) string {
		msg, _ := m["message"].(map[string]any)
		content, _ := msg["content"].([]any)
		if len(content) == 0 {
			return ""
		}
		blk, _ := content[0].(map[string]any)
		s, _ := blk["text"].(string)
		return s
	}

	inited := false
	turn := 0
	hung := false
	for {
		m, ok := readLine()
		if !ok {
			if scenario == "exitcode" {
				os.Exit(7) // fails on stdin EOF
			}
			return
		}
		switch m["type"] {
		case "control_request":
			req, _ := m["request"].(map[string]any)
			if req["subtype"] == "interrupt" && hung && scenario != "deaf" {
				fakeEmit(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": m["request_id"]}})
				fakeEmit(map[string]any{"type": "result", "subtype": "error_during_execution", "is_error": true,
					"session_id": fmt.Sprintf("sess-%d", os.Getpid()), "usage": map[string]any{}})
				hung = false
			} else if req["subtype"] == "interrupt" && !hung && scenario != "deaf" {
				fakeEmit(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": m["request_id"]}})
			}
		case "user":
			turn++
			fakeRecordUserInput(m)
			text := userText(m)
			if !inited {
				fakeInit(tools, servers, status, apiSource)
				inited = true
			}
			id := fmt.Sprintf("msg-%d", turn)
			switch scenario {
			case "exit":
				os.Stderr.WriteString("boom: auth failed sk-ant-abc123 token=xyz\n")
				os.Exit(3)
			case "echo":
				fakeAssistant(id, fakeText(text))
				fakeResult(false, "")
			case "tool":
				fakeStreamText(id, "Looking")
				fakeAssistant(id, fakeText("Looking"), fakeTool("toolu_1", "mcp__fazai__screenshot"))
				fakeAssistant(id, fakeTool("toolu_1", "mcp__fazai__screenshot"))
				fakeResult(false, "")
			case "toolimage":
				fakeStreamText(id, "Looking")
				fakeAssistant(id, fakeText("Looking"), fakeTool("toolu_1", "mcp__fazai__screenshot"))
				fakeEmit(map[string]any{"type": "user", "parent_tool_use_id": nil, "message": map[string]any{
					"role": "user",
					"content": []map[string]any{{
						"type": "tool_result", "tool_use_id": "toolu_1",
						"content": []map[string]any{{
							"type":   "image",
							"source": map[string]any{"type": "base64", "media_type": "image/png", "data": fakeImagePayload},
						}},
					}},
				}})
				fakeAssistant(id, fakeTool("toolu_1", "mcp__fazai__screenshot"))
				fakeResult(false, "")
			case "basiclose":
				if turn == 1 {
					fakeBasicAnswer(id)
				} else {
					os.Exit(3)
				}
			case "resultexit":
				// More deltas than any inbound queue holds, the terminal result last, then
				// an immediate exit: only an orderly drain delivers the result.
				parts := make([]string, 14)
				for i := range parts {
					parts[i] = "d"
				}
				fakeStreamText(id, parts...)
				fakeAssistant(id, fakeText(strings.Repeat("d", 14)))
				fakeResult(false, "")
				os.Exit(0)
			case "blockwrite":
				// A verified can_use_tool whose answer (echoing the 256 KiB input) cannot fit the
				// stdin pipe, then silence: the session's reply write blocks holding its write
				// lock and nothing reads stdin again.
				fakeStreamText(id, "Working")
				fakeEmit(map[string]any{"type": "control_request", "request_id": "req-big",
					"request": map[string]any{"subtype": "can_use_tool", "tool_name": "mcp__fazai__click",
						"input": map[string]any{"blob": strings.Repeat("a", 256<<10)}}})
				time.Sleep(2 * time.Minute)
				return
			case "badresult":
				fakeEmit(map[string]any{"type": "result", "subtype": "success", "is_error": false, "total_cost_usd": -1.5,
					"session_id": "s", "usage": map[string]any{}})
			case "resultonly":
				fakeResult(false, "only the result text")
			case "nested":
				fakeEmit(map[string]any{"type": "assistant", "parent_tool_use_id": "toolu_x",
					"message": map[string]any{"id": id, "content": []map[string]any{fakeText("sub agent")}}})
				fakeResult(false, "")
			case "streamtool":
				fakeEmit(map[string]any{"type": "stream_event", "event": map[string]any{
					"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "tool_use", "id": "toolu_5", "name": "Bash"},
				}})
				fakeResult(false, "")
			case "dupe":
				for i := 0; i < 2; i++ {
					fakeEmit(map[string]any{"type": "assistant", "uuid": "u-1", "parent_tool_use_id": nil,
						"message": map[string]any{"id": id, "content": []map[string]any{fakeText("once")}}})
				}
				fakeResult(false, "")
			case "lostimage":
				fakeAssistant(id, fakeText(lostImagePrefix+" and was removed."))
				fakeAssistant(id+"-b", fakeText("Done."))
				fakeResult(false, "Done.")
			case "badtool":
				fakeAssistant(id, fakeTool("toolu_9", "Bash"))
				fakeResult(false, "")
			case "large":
				fakeAssistant(id, fakeText(strings.Repeat("a", 3<<20)))
				fakeResult(false, "")
			case "error":
				fakeResult(true, "Invalid API key · Please run /login")
			case "modelmachine":
				diagnostic := "There's an issue with the selected model (stale-model). It may not exist or you may not have access to it."
				fakeEmit(map[string]any{"type": "assistant", "error": "model_not_found", "is_api_error_message": true, "parent_tool_use_id": nil,
					"message": map[string]any{"id": id, "role": "assistant", "content": []map[string]any{fakeText(diagnostic)}}})
				fakeEmit(map[string]any{
					"type": "result", "subtype": "success", "is_error": true, "result": "upstream request failed", "api_error_status": 404,
					"duration_ms": 12, "duration_api_ms": 10, "num_turns": 1,
					"session_id": fmt.Sprintf("sess-%d", os.Getpid()), "total_cost_usd": 0,
					"usage": map[string]any{"input_tokens": 1, "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0, "output_tokens": 1},
				})
			case "modelterminal":
				diagnostic := "There's an issue with the selected model (stale-model). It may not exist or you may not have access to it."
				fakeEmit(map[string]any{
					"type": "result", "subtype": "success", "is_error": true, "result": diagnostic, "api_error_status": 404,
					"duration_ms": 12, "duration_api_ms": 10, "num_turns": 1,
					"session_id": fmt.Sprintf("sess-%d", os.Getpid()), "total_cost_usd": 0,
					"usage": map[string]any{"input_tokens": 1, "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0, "output_tokens": 1},
				})
			case "generic404":
				fakeEmit(map[string]any{
					"type": "result", "subtype": "success", "is_error": true, "result": "The API endpoint was not found", "api_error_status": 404,
					"duration_ms": 12, "duration_api_ms": 10, "num_turns": 1,
					"session_id": fmt.Sprintf("sess-%d", os.Getpid()), "total_cost_usd": 0,
					"usage": map[string]any{"input_tokens": 1, "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0, "output_tokens": 1},
				})
			case "hang", "deaf":
				fakeStreamText(id, "Working")
				hung = true
			case "hangonce":
				if turn == 1 {
					fakeStreamText(id, "Working")
					hung = true
					continue
				}
				fakeStreamText(id, "Done")
				fakeAssistant(id, fakeText("Done"))
				fakeResult(false, "")
			case "canuse":
				var got []string
				for i, tool := range []string{"Bash", "mcp__fazai__click"} {
					fakeEmit(map[string]any{"type": "control_request", "request_id": fmt.Sprintf("req-%d", i),
						"request": map[string]any{"subtype": "can_use_tool", "tool_name": tool, "input": map[string]any{"a": 1}}})
					r, ok := readLine()
					if !ok {
						return
					}
					resp, _ := r["response"].(map[string]any)
					inner, _ := resp["response"].(map[string]any)
					got = append(got, fmt.Sprintf("%v:%v:%v", resp["request_id"], inner["behavior"], inner["updatedInput"]))
				}
				fakeAssistant(id, fakeText(strings.Join(got, "|")))
				fakeResult(false, "")
			default: // basic, flood, builtin, notools, othermcp
				fakeBasicAnswer(id)
			}
		}
	}
}
