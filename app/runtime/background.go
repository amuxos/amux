package runtime

import (
	"context"
	"errors"
	"strings"

	"github.com/amuxos/amux/internal/session"
	"github.com/amuxos/amux/internal/task"
	pb "github.com/amuxos/amux/internal/transport/pbgen"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Only the Hub admits a follow-up. A correction never writes the mailbox:
// after an ambiguous send neither side can safely create a second copy.
func (s *taskServer) UpdateBackgroundTask(ctx context.Context, req *pb.UpdateBackgroundTaskRequest) (*pb.UpdateBackgroundTaskResponse, error) {
	if req.GetAction() != "correct" || req.ParentSessionId == "" || req.TaskId == "" || strings.TrimSpace(req.Text) == "" {
		return nil, status.Error(codes.InvalidArgument, "invalid background correction")
	}
	if s.ctrl == nil || s.runner == nil {
		return nil, status.Error(codes.Unavailable, "task control unavailable")
	}
	run, err := s.runner.Get(req.TaskId)
	if err != nil {
		return nil, status.Errorf(codes.NotFound, "%v", err)
	}
	if run.ID != req.TaskId || run.ParentSessionID != req.ParentSessionId || run.Mode != task.ModePersistent || run.AgentInstanceID == "" {
		return nil, status.Error(codes.PermissionDenied, "background task mismatch")
	}
	return s.ctrl.correctBackgroundRun(ctx, run, req.Text)
}

func (c *taskController) correctBackgroundRun(ctx context.Context, run *task.TaskRun, text string) (*pb.UpdateBackgroundTaskResponse, error) {
	out := &pb.UpdateBackgroundTaskResponse{TaskId: run.ID, AgentInstanceId: run.AgentInstanceID, Delivery: "unavailable"}
	if run.Status == task.StatusCancelling || run.Status == task.StatusCancelled {
		return nil, status.Error(codes.FailedPrecondition, "cannot correct a cancelled task")
	}
	if run.Status != task.StatusRunning || run.TurnID == "" {
		return out, nil
	}
	sess, ok := c.findInstanceSession(run.AgentInstanceID)
	if !ok {
		return out, nil
	}
	snap := sess.Snapshot()
	if snap.ID != run.ChildSessionId || snap.OwnerTaskId != run.ID || snap.AgentInstanceID != run.AgentInstanceID {
		return out, nil
	}
	input := session.FrameSteerInput(session.SteerNoteSourceCoordinator, session.TextUserInput(text))
	_, err := sess.SteerInput(ctx, session.SteerNoteSourceCoordinator, input, run.TurnID, session.TurnAuthorization{})
	if errors.Is(err, session.ErrSteerUnavailable) {
		return out, nil
	}
	if err != nil {
		return nil, status.Errorf(codes.Unknown, "steer outcome unknown: %v", err)
	}
	out.Delivery = "steered"
	return out, nil
}
