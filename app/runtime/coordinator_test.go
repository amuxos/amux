package runtime

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/amuxos/amux/internal/agentprofile"
	"github.com/amuxos/amux/internal/session"
	pb "github.com/amuxos/amux/internal/transport/pbgen"
)

func TestCoordinatorOptIn(t *testing.T) {
	for _, source := range []string{"", "cli", "desktop", "lark", "web", "webconsole", "console", "tui", "feishu"} {
		req := &pb.SubmitRequest{Source: source, Text: "a question"}
		if eligibleInput(req) {
			t.Fatal("active by default")
		}
		req.CoordinateInput = true
		if !eligibleInput(req) {
			t.Fatal("missing entry", source)
		}
		req.ExpectedAgentSessionId = "pinned"
		if eligibleInput(req) {
			t.Fatal("routed a pinned answer")
		}
	}
	for _, req := range []*pb.SubmitRequest{{Text: "/clear"}, {Text: "question", Control: "compact"}, {Text: "schedule", Source: "schedule"}, {Text: "notice", Source: "subtask"}, {Text: "internal", Source: "coordinator"}, {Text: "draft", LocalExpertAuthoring: true}} {
		req.CoordinateInput = true
		if eligibleInput(req) {
			t.Fatal("routed control", req)
		}
	}
	if p, _ := routingModel(session.Snapshot{AgentType: "codex", LaunchSpec: `{"profile_spec":{"configured_model":"unknown","provider":{"base_url":"http://untrusted"}}}`}); p != nil {
		t.Fatal("accepted untrusted endpoint")
	}
}

func TestCoordinatorUsesSelectedModelAndEffort(t *testing.T) {
	for _, effort := range []string{"", "low", "medium", "high", "xhigh"} {
		t.Run("effort-"+effort, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var data map[string]any
				if json.NewDecoder(r.Body).Decode(&data) != nil || r.URL.Path != "/v1/chat/completions" || r.Header.Get("X-Session-Id") != "the-session" || data["model"] != "chosen" || data["tools"] != nil {
					t.Error("unexpected request")
				}
				if actual, ok := data["reasoning_effort"]; ok != (effort != "") || ok && actual != effort {
					t.Errorf("effort = %v", actual)
				}
				if !strings.Contains(data["messages"].([]any)[1].(map[string]any)["content"].(string), "hello") {
					t.Error("missing view")
				}
				json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]any{"content": `{"actions":[{"action":"answer"}]}`}}}})
			}))
			defer srv.Close()
			plan, ok := requestPlan(t.Context(), srv.Client(), &agentprofile.Provider{UpstreamModel: "chosen", BaseURL: srv.URL + "/v1"}, effort, "the-session", []byte(`{"message":"hello"}`))
			if !ok || !json.Valid(plan) {
				t.Fatal("missing JSON plan")
			}
		})
	}
}
