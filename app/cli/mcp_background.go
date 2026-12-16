package cli

import (
	"context"
	"encoding/json"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/amuxos/amux/internal/i18n"
	"github.com/amuxos/amux/internal/mcp"
	"github.com/amuxos/amux/internal/task"
	pb "github.com/amuxos/amux/internal/transport/pbgen"
)

func backgroundCopy(key string) string {
	t := commandCatalog.Text("mcp.background." + key)
	return t.For(i18n.English) + " " + t.For(i18n.Chinese)
}

func backgroundTools() []mcp.Tool {
	return []mcp.Tool{
		{Name: "amux.coordinate", Description: backgroundCopy("coordinate"), InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["decision_id","actions"],"properties":{"decision_id":{"type":"string","minLength":1},"actions":{"type":"array","minItems":1,"maxItems":12,"items":{"type":"object","additionalProperties":false,"required":["action"],"properties":{"action":{"type":"string","enum":["create","correct","append","cancel","status","answer","clarify"]},"profile":{"type":"string"},"target":{"type":"string"},"text":{"type":"string"},"once":{"type":"boolean"},"after":{"type":"array","items":{"type":"integer","minimum":1}}}}}}}`)},
		{Name: "amux.background_list", Description: backgroundCopy("list"), InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)},
		{Name: "amux.background_update", Description: backgroundCopy("update"), InputSchema: json.RawMessage(`{
            "type":"object","properties":{
                "task_id":{"type":"string","minLength":1},
                "action":{"type":"string","enum":["append","correct","cancel"]},
                "text":{"type":"string","minLength":1}
            },"required":["task_id","action"],"additionalProperties":false
        }`)},
	}
}

func (h *mcpHandler) background(ctx context.Context, name string, args json.RawMessage) mcp.ToolResult {
	parent := strings.TrimSpace(os.Getenv("AMUX_SESSION_ID"))
	if parent == "" {
		return mcp.ErrorText(backgroundCopy("parent"))
	}
	var a struct {
		TaskID string `json:"task_id"`
		Action string `json:"action"`
		Text   string `json:"text"`
	}
	if name == "amux.background_update" {
		if json.Unmarshal(args, &a) != nil || strings.TrimSpace(a.TaskID) == "" {
			return mcp.ErrorText(backgroundCopy("invalid"))
		}
		switch a.Action {
		case "cancel":
			// A model may include a human explanation. Cancellation is keyed
			// only by task ID. Never deliver that text as input to the worker.
			a.Text = ""
		case "append", "correct":
			if strings.TrimSpace(a.Text) == "" {
				return mcp.ErrorText(backgroundCopy("invalid"))
			}
		default:
			return mcp.ErrorText(backgroundCopy("invalid"))
		}
	}
	client, closeFn, err := newTaskClient()
	if err != nil {
		return mcp.ErrorText(err.Error())
	}
	defer closeFn()
	if name == "amux.background_list" {
		resp, err := client.ListSubtasks(ctx, &pb.ListSubtasksRequest{BackgroundParentSessionId: parent})
		if err != nil {
			return mcp.ErrorText(err.Error())
		}
		return backgroundListView(parent, resp)
	}
	out, err := client.UpdateBackgroundTask(ctx, &pb.UpdateBackgroundTaskRequest{ParentSessionId: parent, TaskId: a.TaskID, Action: a.Action, Text: a.Text})
	if err != nil {
		return mcp.ErrorText(backgroundCopy("uncertain") + " " + err.Error())
	}
	if out.GetTaskId() == "" || out.GetAgentInstanceId() == "" || out.GetDelivery() == "" {
		return mcp.ErrorText(backgroundCopy("uncertain"))
	}
	return mcp.Text(toJSON(out))
}

type backgroundWork struct {
	Instance string              `json:"agent_instance_id"`
	Goal     string              `json:"goal_preview"`
	Open     []backgroundRunView `json:"open_runs"`
	Latest   backgroundRunView   `json:"latest_run"`
}
type backgroundRunView struct {
	ID          string      `json:"task_id"`
	Status      task.Status `json:"status"`
	Preview     string      `json:"preview"`
	RequestedAt time.Time   `json:"requested_at"`
}

func backgroundListView(parent string, resp *pb.ListSubtasksResponse) mcp.ToolResult {
	// Older Hubs can ignore the filter. Never render their unscoped response.
	if resp == nil || resp.ReportingRuntimes == nil {
		return mcp.ErrorText(backgroundCopy("read"))
	}
	byID := make(map[string]*backgroundWork)
	work := make([]*backgroundWork, 0)
	for _, raw := range resp.TasksJson {
		var row task.BackgroundRun
		if json.Unmarshal(raw, &row) != nil || row.ParentSessionID != parent || row.ID == "" || row.AgentInstanceID == "" {
			return mcp.ErrorText(backgroundCopy("read"))
		}
		w := byID[row.AgentInstanceID]
		if w == nil {
			w = &backgroundWork{Instance: row.AgentInstanceID, Goal: row.Preview, Open: []backgroundRunView{}}
			byID[row.AgentInstanceID] = w
			work = append(work, w)
		}
		// Each instance has one sticky Runtime, which returns admission order.
		w.Latest = backgroundRunView{ID: row.ID, Status: row.Status, Preview: row.Preview, RequestedAt: row.RequestedAt}
		if !row.Status.IsTerminal() {
			w.Open = append(w.Open, w.Latest)
		}
	}
	sort.Slice(work, func(i, j int) bool {
		a, b := work[i], work[j]
		if (len(a.Open) > 0) != (len(b.Open) > 0) {
			return len(a.Open) > 0
		}
		if a.Latest.RequestedAt.Equal(b.Latest.RequestedAt) {
			return a.Instance < b.Instance
		}
		return a.Latest.RequestedAt.After(b.Latest.RequestedAt)
	})
	return mcp.Text(toJSON(map[string]any{"work": work, "connected_runtimes": resp.ConnectedRuntimes, "reporting_runtimes": resp.GetReportingRuntimes(),
		"partial": resp.ConnectedRuntimes == 0 || resp.GetReportingRuntimes() != resp.ConnectedRuntimes}))
}

func (h *mcpHandler) coordinate(ctx context.Context, args json.RawMessage) mcp.ToolResult {
	parent := strings.TrimSpace(os.Getenv("AMUX_SESSION_ID"))
	if parent == "" {
		return mcp.ErrorText(backgroundCopy("parent"))
	}
	var req struct {
		ID      string            `json:"decision_id"`
		Actions []json.RawMessage `json:"actions"`
	}
	if json.Unmarshal(args, &req) != nil || req.ID == "" || len(req.Actions) == 0 {
		return mcp.ErrorText(backgroundCopy("invalid"))
	}
	plan, _ := json.Marshal(map[string]any{"actions": req.Actions})
	client, closeFn, err := newTaskClient()
	if err != nil {
		return mcp.ErrorText(err.Error())
	}
	defer closeFn()
	resp, err := client.Coordinate(ctx, &pb.CoordinateRequest{ParentSessionId: parent, DecisionId: req.ID, PlanJson: plan})
	if err != nil || len(resp.GetReceiptJson()) == 0 {
		return mcp.ErrorText(backgroundCopy("uncertain"))
	}
	return mcp.Text(string(resp.ReceiptJson))
}
