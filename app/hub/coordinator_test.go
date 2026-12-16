package hub

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/amuxos/amux/internal/agentprofile"
	"github.com/amuxos/amux/internal/coordinator"
	"github.com/amuxos/amux/internal/task"
	pb "github.com/amuxos/amux/internal/transport/pbgen"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestCoordinateScopedSingleCommit(t *testing.T) {
	var got task.Spec
	hub := parentExecutionHub(t, &got, "")
	r := newParentExecutionRouter(t, hub, nil)
	enabled := false
	r.parentNotify = &parentNotifier{enabled: func() bool { return enabled }}
	ctx := t.Context()
	req := &pb.CoordinateRequest{ParentSessionId: "parent-session", TurnId: "parent-turn", Text: "status"}
	if _, err := r.Coordinate(ctx, req); status.Code(err) != codes.FailedPrecondition {
		t.Fatal("off", err)
	}
	enabled = true
	base := hub.routeFn
	hub.routeFn = func(target, method string, payload any) (*pb.TunnelMsg, error) {
		if method == pb.TaskMethodBackgroundList {
			return respJSON(t, &pb.ListSubtasksResponse{}), nil
		}
		return base(target, method, payload)
	}
	t.Setenv("AMUX_HOME", t.TempDir())
	prepared, err := r.Coordinate(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	var v coordinator.View
	if json.Unmarshal(prepared.ContextJson, &v) != nil || v.Current == "" || v.Partial {
		t.Fatal(v)
	}
	decision := &pb.CoordinateRequest{ParentSessionId: req.ParentSessionId, DecisionId: prepared.DecisionId, PlanJson: []byte(`{"actions":[{"action":"cancel","target":"foreign"}]}`)}
	if _, err := r.Coordinate(ctx, decision); status.Code(err) != codes.InvalidArgument {
		t.Fatal("foreign", err)
	}
	decision.PlanJson = []byte(`{"actions":[{"action":"status"}]}`)
	decision.TurnId = "earlier"
	if _, err := r.Coordinate(ctx, decision); status.Code(err) != codes.FailedPrecondition {
		t.Fatal("stale", err)
	}
	decision.TurnId = req.TurnId
	first, err := r.Coordinate(ctx, decision)
	if err != nil || len(first.ReceiptJson) == 0 {
		t.Fatal(err)
	}
	again, err := r.Coordinate(ctx, decision)
	if err != nil || string(again.ReceiptJson) != string(first.ReceiptJson) || len(r.decisions.history[req.ParentSessionId]) != 1 {
		t.Fatal("decision replay", err)
	}
	decision.PlanJson = []byte(`{"actions":[{"action":"create"}]}`)
	if _, err := r.Coordinate(ctx, decision); status.Code(err) != codes.AlreadyExists || got.Task != "" {
		t.Fatal("duplicate action", err)
	}
}
func TestCoordinatorRoutingPolicy(t *testing.T) {
	for _, mode := range []string{"fixed", "auto", "preferred", ""} {
		ref, policy, profiles := candidates("team/expert@1", []agentprofile.Profile{{Name: "expert", Namespace: "team", RoutingMode: mode}, {Namespace: "team", Name: "second"}})
		if ref != "team/expert" || (mode == "" && policy != "preferred") || (mode != "" && mode != policy) || (len(profiles) == 1) != (mode == "fixed") {
			t.Fatal(ref, policy, profiles)
		}
	}
	_, mode, list := candidates("missing/expert", nil)
	if mode != "fixed" || len(list) != 0 {
		t.Fatal("unknown expert switched silently")
	}
}
func TestCoordinatorDependencyBarrier(t *testing.T) {
	var got task.Spec
	hub := parentExecutionHub(t, &got, "")
	r := newParentExecutionRouter(t, hub, nil)
	root := filepath.Join(t.TempDir(), "notify.json")
	r.parentNotify = newPersistentParentNotifier(root)
	r.parentNotify.enabled = func() bool { return false }
	p, _ := r.parentSession("parent-session")
	action := coordinator.Action{Kind: "create", Profile: "claude", Text: "summarize", Once: true, After: []int{1, 2}}
	prior := []actionReceipt{{Task: "a", Delivery: "submitted"}, {Task: "b", Delivery: "submitted"}}
	if r.holdDependent(p, action, prior).Delivery != "waiting_for_dependencies" {
		t.Fatal("missing barrier")
	}
	r.parentNotify = newPersistentParentNotifier(root)
	r.parentNotify.enabled = func() bool { return false }
	state := task.StatusRunning
	count := 0
	base := hub.routeFn
	for _, id := range []string{"a", "b"} {
		r.index.put(id, taskPlacement{TargetID: "t1", ParentSessionID: p.SessionID})
	}
	hub.routeFn = func(target, method string, payload any) (*pb.TunnelMsg, error) {
		switch method {
		case pb.TaskMethodGet:
			id := payload.(*pb.GetSubtaskRequest).Id
			run := task.TaskRun{ID: id, ParentSessionID: p.SessionID, Status: task.StatusSucceeded, Result: &task.TaskResult{Summary: "test output"}}
			if id == "b" {
				run.Status = state
			}
			raw, _ := json.Marshal(run)
			return respJSON(t, &pb.GetSubtaskResponse{TaskJson: raw}), nil
		case pb.TaskMethodSubmit:
			count++
		}
		return base(target, method, payload)
	}
	if res := r.releaseDependents(t.Context(), p, "a"); len(res.ReceiptJson) != 0 || count != 0 {
		t.Fatal("early")
	}
	state = task.StatusSucceeded
	r.releaseDependents(t.Context(), p, "b")
	r.releaseDependents(t.Context(), p, "a")
	if count != 1 {
		t.Fatalf("submitted %d", count)
	}
}
