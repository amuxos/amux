package hub

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/amuxos/amux/internal/agentinstance"
	"github.com/amuxos/amux/internal/executionauth"
	"github.com/amuxos/amux/internal/task"
	pb "github.com/amuxos/amux/internal/transport/pbgen"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The MCP host supplies the parent, never the model. For delegated agents
// verify the exact launch as well as normal Task/Instance execution authority.
// A legacy host without actor credentials retains its local trust boundary.
func (r *taskRouter) backgroundParent(ctx context.Context, id string) (parentSessionContext, error) {
	parent, ok := r.parentSession(id)
	if !ok || parent.SessionID != id || parent.OwnerTaskID != "" {
		return parent, status.Error(codes.PermissionDenied, "ordinary parent session required")
	}
	actor, err := authenticatedActor(ctx, r.principals)
	if err != nil {
		return parent, err
	}
	if (actor != nil && actor.Delegated) || parent.Identity.Identified() || r.fleetIsolationActive() {
		if !executionauth.New(r.principals).CallerSessionAccess(actor, executionauth.SessionFacts{ID: id}, r.executionSessionFacts()).Allowed {
			return parent, status.Error(codes.PermissionDenied, "background parent credential mismatch")
		}
	}
	return parent, nil
}

func (r *taskRouter) UpdateBackgroundTask(ctx context.Context, req *pb.UpdateBackgroundTaskRequest) (*pb.UpdateBackgroundTaskResponse, error) {
	switch req.GetAction() {
	case "cancel":
		if req.Text != "" {
			return nil, status.Error(codes.InvalidArgument, "cancel does not accept text")
		}
	case "append", "correct":
		if strings.TrimSpace(req.Text) == "" {
			return nil, status.Error(codes.InvalidArgument, "text required")
		}
	default:
		return nil, status.Error(codes.InvalidArgument, "invalid background action")
	}
	if req.TaskId == "" || req.ParentSessionId == "" {
		return nil, status.Error(codes.InvalidArgument, "task and parent required")
	}
	parent, err := r.backgroundParent(ctx, req.ParentSessionId)
	if err != nil {
		return nil, err
	}
	raw, err := r.getSubtaskForControlPlane(ctx, req.TaskId)
	if err != nil {
		return nil, err
	}
	var run task.TaskRun
	if json.Unmarshal(raw, &run) != nil || run.ID != req.TaskId || run.ParentSessionID != parent.SessionID ||
		run.Mode != task.ModePersistent || run.AgentInstanceID == "" || r.instances == nil {
		return nil, status.Error(codes.PermissionDenied, "background task mismatch")
	}
	if err := r.authorizeExecutionMutation(ctx, run.ExecutionIdentity, parent.SessionID, "task"); err != nil {
		return nil, err
	}
	inst, err := r.instances.Get(run.AgentInstanceID)
	if err != nil || inst.OwnerSessionID != parent.SessionID || inst.Status == agentinstance.StatusArchived ||
		inst.TargetID == "" || !r.connected(inst.TargetID) || (run.TargetID != "" && run.TargetID != inst.TargetID) {
		return nil, status.Error(codes.FailedPrecondition, "background instance unavailable")
	}
	if err := r.authorizeExecutionMutation(ctx, inst.ExecutionIdentity, parent.SessionID, "agent instance"); err != nil {
		return nil, err
	}
	// SubmitSubtask checks the parent on append. Direct controls also require an active Turn.
	if req.Action != "append" {
		active, err := r.activeParentTurn(ctx, parent)
		if err != nil {
			return nil, err
		}
		if err := checkDecisionTurn(ctx, active.GetTurnId()); err != nil {
			return nil, err
		}
		if !active.Active || active.TurnId == "" {
			return nil, status.Error(codes.FailedPrecondition, "parent session has no active turn")
		}
	}
	out := &pb.UpdateBackgroundTaskResponse{AgentInstanceId: inst.ID, TaskId: run.ID}
	if req.Action == "cancel" {
		if run.Status.IsTerminal() {
			return nil, status.Error(codes.FailedPrecondition, "task already finished")
		}
		result, err := r.CancelSubtask(ctx, &pb.CancelSubtaskRequest{Id: run.ID})
		if err != nil {
			return nil, err
		}
		if !result.GetOk() {
			return nil, status.Error(codes.Unknown, "cancellation not acknowledged")
		}
		out.Delivery = "cancel_requested"
		return out, nil
	}
	if req.Action == "correct" && (run.Status == task.StatusCancelling || run.Status == task.StatusCancelled) {
		return nil, status.Error(codes.FailedPrecondition, "cancelled task requires explicit continuation")
	}
	if req.Action == "correct" && run.Status == task.StatusRunning {
		msg, err := r.hub.Route(ctx, inst.TargetID, pb.TaskMethodBackgroundSteer, req)
		if err != nil {
			return nil, status.Errorf(codes.Unknown, "unconfirmed correction: %v", err)
		}
		var receipt pb.UpdateBackgroundTaskResponse
		if msg == nil || msg.Error != "" || json.Unmarshal(msg.Payload, &receipt) != nil ||
			receipt.TaskId != run.ID || receipt.AgentInstanceId != inst.ID ||
			(receipt.Delivery != "steered" && receipt.Delivery != "unavailable") {
			return nil, status.Error(codes.Unknown, "unconfirmed correction")
		}
		if receipt.Delivery == "steered" {
			return &receipt, nil
		}
	}
	// A new TaskRun goes through the same admission, capacity reservation,
	// launch identity validation and notification path as instance_followup.
	spec := task.Spec{Mode: task.ModePersistent, AgentInstanceID: inst.ID, ParentSessionID: parent.SessionID,
		Task: req.Text, Isolation: run.IsolationMode, PermissionPolicy: run.PermissionPolicy,
		TimeoutSeconds: run.TimeoutSeconds, ResultGranularity: run.ResultGranularity}
	data, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	accepted, err := r.SubmitSubtask(ctx, &pb.SubmitSubtaskRequest{SpecJson: data})
	if err != nil {
		return nil, err
	}
	out.TaskId = taskIDFromJSON(accepted.TaskJson)
	if out.TaskId == "" {
		return nil, status.Error(codes.Unknown, "unconfirmed follow-up")
	}
	out.Delivery = "submitted"
	return out, nil
}
