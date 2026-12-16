package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/amuxos/amux/internal/task"
	pb "github.com/amuxos/amux/internal/transport/pbgen"
)

func TestBackgroundToolsScopedDispatch(t *testing.T) {
	cap := withTaskClient(t)
	h := &mcpHandler{}
	for _, name := range []string{"amux.background_list", "amux.background_update"} {
		tool := findMCPTool(t, amuxTools(), name)
		if !strings.Contains(tool.Description, "Session") || !strings.Contains(tool.Description, "会话") {
			t.Fatal(tool.Description)
		}
		t.Setenv("AMUX_SESSION_ID", "")
		got, err := h.handle(t.Context(), name, json.RawMessage("{}"))
		if err != nil || !got.IsError || !strings.Contains(got.Content[0].Text, "会话") {
			t.Fatalf("missing Session: %+v %v", got, err)
		}
	}
	t.Setenv("AMUX_SESSION_ID", "parent")
	reporting := int32(1)
	cap.listResp = &pb.ListSubtasksResponse{ReportingRuntimes: &reporting, ConnectedRuntimes: 2}
	for _, row := range []task.BackgroundRun{
		{ID: "old", ParentSessionID: "parent", AgentInstanceID: "A", Status: task.StatusSucceeded, Preview: "original goal"},
		{ID: "running", ParentSessionID: "parent", AgentInstanceID: "A", Status: task.StatusRunning, Preview: "continue"},
		{ID: "queued", ParentSessionID: "parent", AgentInstanceID: "A", Status: task.StatusPending, Preview: "again"},
		{ID: "done", ParentSessionID: "parent", AgentInstanceID: "B", Status: task.StatusFailed, Preview: "other"},
	} {
		raw, _ := json.Marshal(row)
		cap.listResp.TasksJson = append(cap.listResp.TasksJson, raw)
	}
	res, err := h.handle(t.Context(), "amux.background_list", nil)
	if err != nil || res.IsError || cap.listReq.BackgroundParentSessionId != "parent" {
		t.Fatal(err, res)
	}
	var v struct {
		Work    []backgroundWork
		Partial bool
	}
	if err := json.Unmarshal([]byte(res.Content[0].Text), &v); err != nil || len(v.Work) != 2 || !v.Partial ||
		v.Work[0].Goal != "original goal" || v.Work[0].Latest.ID != "queued" || len(v.Work[0].Open) != 2 ||
		v.Work[0].Open[0].ID != "running" || v.Work[1].Latest.ID != "done" || strings.Contains(res.Content[0].Text, "execution_identity") {
		t.Fatal(err, res)
	}
	if !backgroundListView("other", cap.listResp).IsError || !backgroundListView("parent", &pb.ListSubtasksResponse{}).IsError {
		t.Fatal("accepted unscoped response")
	}
	for _, bad := range []string{`{}`, `{"task_id":"t","action":"append"}`, `{"action":"cancel","text":"x","task_id":" "}`, `{"action":"all","task_id":"t","text":"x"}`} {
		res, _ := h.handle(t.Context(), "amux.background_update", json.RawMessage(bad))
		if !res.IsError || cap.backgroundReq != nil {
			t.Fatal(bad, res)
		}
	}
	res, err = h.handle(t.Context(), "amux.background_update", json.RawMessage(`{"task_id":"to-stop","action":"cancel","text":"只停止排队的第三项"}`))
	if err != nil || res.IsError || cap.backgroundReq.GetTaskId() != "to-stop" || cap.backgroundReq.GetAction() != "cancel" || cap.backgroundReq.GetText() != "" {
		t.Fatal("cancel must discard the explanation", res, err, cap.backgroundReq)
	}
	res, err = h.handle(t.Context(), "amux.background_update", json.RawMessage(`{"task_id":"queued","action":"append","text":"and cost"}`))
	if err != nil || res.IsError || cap.backgroundReq.ParentSessionId != "parent" || cap.backgroundReq.Text != "and cost" ||
		cap.backgroundReq.TaskId != "queued" || !strings.Contains(res.Content[0].Text, "submitted") {
		t.Fatal(res, err, cap.backgroundReq)
	}
}

func TestAsyncTaskReceiptDistinguishesAutomaticDelivery(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		for _, instance := range []string{"", "agent-one"} {
			out := asyncTaskReceipt(&task.TaskRun{ID: "task-1", Status: task.StatusPending}, instance, enabled)
			var fields map[string]any
			if err := json.Unmarshal([]byte(out.Content[0].Text), &fields); err != nil {
				t.Fatal(err)
			}
			if enabled && (!strings.Contains(out.Content[0].Text, "不要提前计算") || !strings.Contains(out.Content[0].Text, "Do not predict")) {
				t.Fatal(fields)
			}
			if fields["parent_notice_scheduled"] != enabled || fields["task_id"] != "task-1" ||
				(fields["next_action"] == "acknowledge_and_end_turn_without_polling") != enabled ||
				(fields["agent_instance_id"] != nil) != (instance != "") {
				t.Fatal(fields)
			}
		}
	}
}

func TestBackgroundPreferenceOnlyForCurrentSessionWithImplicitMode(t *testing.T) {
	client := withTaskClient(t)
	handler := &mcpHandler{}
	for _, tc := range []struct {
		session, args string
		want          bool
	}{
		{"parent", `{"agent":"claude","task":"work"}`, true},
		{"parent", `{"agent":"claude","task":"work","mode":"ephemeral"}`, false},
		{"", `{"agent":"claude","task":"work"}`, false},
		{"parent", `{"agent":"claude","task":"work","parent_session_id":"other"}`, false},
	} {
		t.Setenv("AMUX_SESSION_ID", tc.session)
		resp, err := handler.submit(t.Context(), json.RawMessage(tc.args), false)
		if err != nil || resp.IsError || client.preferPersistent != tc.want {
			t.Fatalf("case %+v: %v %v", tc, resp, err)
		}
	}
}

func TestCoordinateOnlySubmitsDecisionsForOwnSession(t *testing.T) {
	cap := withTaskClient(t)
	h := &mcpHandler{}
	t.Setenv("AMUX_SESSION_ID", "parent")
	tool := findMCPTool(t, amuxTools(), "amux.coordinate")
	if !json.Valid(tool.InputSchema) || !strings.Contains(tool.Description, "decision_id") || !strings.Contains(tool.Description, "本次输入") {
		t.Fatal(tool)
	}
	for _, arg := range []string{"{}", `{"actions":[{"action":"answer"}]}`, `{"decision_id":"id","actions":[]}`} {
		result, err := h.handle(t.Context(), "amux.coordinate", json.RawMessage(arg))
		if err != nil || !result.IsError || cap.coordinateReq != nil {
			t.Fatal("invalid decision sent", arg)
		}
	}
	result, err := h.handle(t.Context(), "amux.coordinate", json.RawMessage(`{"decision_id":"id","parent_session_id":"spoof","actions":[{"action":"status"}]}`))
	if err != nil || result.IsError || cap.coordinateReq.GetParentSessionId() != "parent" || cap.coordinateReq.DecisionId != "id" {
		t.Fatal(result, err)
	}
}
