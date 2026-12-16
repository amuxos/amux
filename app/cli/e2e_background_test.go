package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Use a deterministic provider, but run the real CLI, Hub, Runtime, brokers,
// MCP handlers and SQLite stores. The parent invokes tools under its own launch
// environment. Both children stay in flight until their own correction arrives.
func TestBackgroundConversationE2E(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	e := newCLIE2E(t)
	e.env = append(e.env, "AMUX_SESSION_ID=", "AMUX_MEMORY_BINDING=", "AMUX_ACTOR_TOKEN=", "AMUX_ACTOR_TOKEN_FILE=")
	e.config(t, "runtime.id", "e2e-target")
	e.config(t, "runtime.name", "e2e-target")
	e.config(t, "bridge.feishu.experimental.steer_foreground", "true")
	e.writeFakeClaude(t)
	dir := t.TempDir()
	script := fmt.Sprintf(`#!/usr/bin/env python3
import json, os, subprocess, sys, pathlib
root=pathlib.Path(%q)
amux=%q
sid="native-"+str(os.getpid())
def record(key, value):
    with (root/key).open("a") as f:
        f.write(json.dumps(value)+"\n")
def emit(**kw):
    print(json.dumps(dict(jsonrpc="2.0", **kw)),flush=True)
def done(mid, result):
    emit(method="event",params={"event":{"provider":"claude","type":"result","result":{"text":result}}})
    emit(method="event",params={"event":{"provider":"claude","type":"turn_done","state":{"state":"turn_done","stop_reason":"end_turn"}}})
    emit(id=mid,result={"state":"turn_done"})
for line in sys.stdin:
    msg=json.loads(line)
    mid,method,params=msg.get("id"),msg.get("method"),msg.get("params") or {}
    text=params.get("text","").split("\n\n[amux coordination",1)[0]
    if method=="session.start":
        sid=params.get("resume") or sid
    if method=="turn.start":
        emit(method="session.id",params={"sessionId":sid})
        if text.startswith("CALL "):
            _,key,tool,data=text.split(" ",3)
            p=subprocess.run([amux,"mcp","call","amux."+tool],input=data,text=True,capture_output=True,timeout=15)
            if p.returncode:
                record("error",p.stdout+p.stderr)
            else:
                record(key,json.loads(json.loads(p.stdout)["content"][0]["text"]))
        elif "task_id=" in text:
            record("notices",[os.environ["AMUX_SESSION_ID"],text])
        else:
            record("children",[sid,text])
            if "HOLD_" in text:
                held=(mid,params["turnToken"])
                continue
        done(mid,"ok "+sid)
        continue
    if method=="turn.steer":
        assert held[1]==params["turnToken"]
        record("corrections",[sid,text])
        emit(id=mid,result={"ok":True})
        done(held[0],"corrected "+sid)
        continue
    emit(id=mid,result={"ok":True})
    if method=="shutdown": break
`, dir, e.amux)
	if err := os.WriteFile(filepath.Join(e.fakeBin, "amux-claude-sdk-sidecar"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	e.startSystemOnFreePort(t)
	e.waitForCommandOutput(t, "hub target", "e2e-target", "system", "target", "list")
	e.run(t, "session", "run", "claude", "-n", "claude-e2e", "--on", "e2e-target")
	read := func(key string) string { data, _ := os.ReadFile(filepath.Join(dir, key)); return string(data) }
	wait := func(key string, n int) string {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			if fail := read("error"); fail != "" {
				t.Fatalf("provider tool error: %s", fail)
			}
			if got := read(key); strings.Count(got, "\n") >= n {
				return got
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("waiting for %s: %s; children=%s, tasks=%s", key, read(key), read("children"), e.run(t, "task", "list"))
		return ""
	}
	call := func(key, tool string, args map[string]string) map[string]any {
		t.Helper()
		raw, _ := json.Marshal(args)
		e.run(t, "session", "send", "e2e-target/claude-e2e", "CALL "+key+" "+tool+" "+string(raw))
		data := wait(key, 1)
		var v map[string]any
		if err := json.Unmarshal([]byte(data), &v); err != nil {
			t.Fatal(data, err)
		}
		t.Log(key, data)
		return v
	}
	spawn := func(key string) map[string]any {
		return call(key, "instance_spawn", map[string]string{"agent": "claude", "task": "HOLD_" + key})
	}
	a := spawn("alpha")
	wait("children", 1)
	// The second request uses the generic asynchronous tool with no mode.
	// It must be just as resumable as the first persistent assignment.
	b := call("beta", "task_submit", map[string]string{"agent": "claude", "task": "HOLD_beta"})
	wait("children", 2)
	if a["parent_notice_scheduled"] != true || b["parent_notice_scheduled"] != true {
		t.Fatalf("missing completion watch receipt: %v, %v", a, b)
	}
	if a["agent_instance_id"] == b["agent_instance_id"] {
		t.Fatal("shared instance")
	}
	list := call("list", "background_list", map[string]string{})
	var running struct{ Work []backgroundWork }
	if err := json.Unmarshal([]byte(read("list")), &running); err != nil || list["partial"] != false || len(running.Work) != 2 {
		t.Fatalf("bad task list: %+v %v", list, err)
	}
	for _, w := range running.Work {
		if len(w.Open) != 1 || w.Open[0].Status != "running" || w.Open[0].ID != w.Latest.ID {
			t.Fatal("both children must be running", list)
		}
	}
	update := func(key, action string, run map[string]any) map[string]any {
		t.Helper()
		result := call(key, "background_update", map[string]string{"action": action, "task_id": run["task_id"].(string), "text": key})
		if result["agent_instance_id"] != run["agent_instance_id"] {
			t.Fatal("wrong instance", result)
		}
		return result
	}
	// Cancel a queued continuation without touching either running sibling.
	skipped := update("skip_alpha", "append", a)
	cancelled := call("cancel", "background_update", map[string]string{"task_id": skipped["task_id"].(string), "action": "cancel", "text": "Cancel this queued run only"})
	if cancelled["delivery"] != "cancel_requested" || cancelled["task_id"] != skipped["task_id"] {
		t.Fatal(cancelled)
	}
	if !strings.Contains(wait("notices", 1), "task_id="+skipped["task_id"].(string)+" status=cancelled") {
		t.Fatal(read("notices"))
	}
	next := update("append_alpha", "append", a)
	if next["delivery"] != "submitted" || next["task_id"] == a["task_id"] || strings.Contains(read("children"), "append_alpha") {
		t.Fatal("append did not queue", next)
	}
	for i, run := range []map[string]any{b, a} {
		key := []string{"correct_beta", "correct_alpha"}[i]
		got := update(key, "correct", run)
		if got["delivery"] != "steered" || got["task_id"] != run["task_id"] {
			t.Fatal(got)
		}
		e.waitForTaskTerminal(t, key, run["task_id"].(string))
		wait("notices", i+2)
	}
	e.waitForTaskTerminal(t, "appended", next["task_id"].(string))
	wait("notices", 4)
	// A correction racing completion is admitted exactly once as a follow-up.
	resumed := update("resume_beta", "correct", b)
	if resumed["delivery"] != "submitted" || resumed["task_id"] == b["task_id"] {
		t.Fatal(resumed)
	}
	e.waitForTaskTerminal(t, "resumed", resumed["task_id"].(string))
	notices := wait("notices", 5)
	for _, r := range []map[string]any{a, b, next, resumed, skipped} {
		pair := "agent_instance_id=" + r["agent_instance_id"].(string) + " task_id=" + r["task_id"].(string)
		if strings.Count(notices, pair) != 1 {
			t.Fatalf("notice for %s: %s", pair, notices)
		}
	}
	parse := func(key string, n int) [][2]string {
		t.Helper()
		lines := strings.Split(strings.TrimSpace(wait(key, n)), "\n")
		if len(lines) != n {
			t.Fatalf("%s count=%d", key, len(lines))
		}
		result := make([][2]string, n)
		for i, line := range lines {
			if err := json.Unmarshal([]byte(line), &result[i]); err != nil {
				t.Fatal(err)
			}
		}
		return result
	}
	receipts := parse("notices", 5)
	for _, notice := range receipts {
		if notice[0] == "" || notice[0] != receipts[0][0] || !strings.Contains(notice[1], "parent_turn_id=") {
			t.Fatalf("misdirected notice: %v", notice)
		}
	}
	children, corrections := parse("children", 4), parse("corrections", 2)
	if children[0][0] == children[1][0] || children[0][0] != children[2][0] || children[1][0] != children[3][0] ||
		corrections[0][0] != children[1][0] || corrections[1][0] != children[0][0] || !strings.Contains(corrections[0][1], "correct_beta") ||
		!strings.Contains(corrections[1][1], "correct_alpha") || !strings.Contains(children[2][1], "append_alpha") || !strings.Contains(children[3][1], "resume_beta") {
		t.Fatalf("wrong child history: %+v %+v", children, corrections)
	}
}
