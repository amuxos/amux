package hub

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/amuxos/amux/internal/agentinstance"
	"github.com/amuxos/amux/internal/principal"
	"github.com/amuxos/amux/internal/registry"
	"github.com/amuxos/amux/internal/task"
	pb "github.com/amuxos/amux/internal/transport/pbgen"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestBackgroundUpdateRoutesOnlySelectedRun(t *testing.T) {
	for _, tc := range []struct {
		name, action                      string
		state                             task.Status
		receipt, delivery                 string
		wantSteer, wantSubmit, wantCancel int
	}{
		{"live", "correct", task.StatusRunning, "steered", "steered", 1, 0, 0},
		{"rejected", "correct", task.StatusRunning, "unavailable", "submitted", 1, 1, 0},
		{"unknown", "correct", task.StatusRunning, "unknown", "", 1, 0, 0},
		{"wrong-receipt", "correct", task.StatusRunning, "wrong", "", 1, 0, 0},
		{"busy", "append", task.StatusRunning, "", "submitted", 0, 1, 0},
		{"finished", "correct", task.StatusSucceeded, "", "submitted", 0, 1, 0},
		{"cancelled", "correct", task.StatusCancelled, "", "", 0, 0, 0},
		{"pending", "cancel", task.StatusPending, "", "cancel_requested", 0, 0, 1},
		{"wrong-parent", "append", task.StatusRunning, "", "", 0, 0, 0},
		{"wrong-owner", "append", task.StatusRunning, "", "", 0, 0, 0},
		{"archived", "append", task.StatusRunning, "", "", 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got task.Spec
			hub := parentExecutionHub(t, &got, "")
			r := newParentExecutionRouter(t, hub, nil)
			r.instances = newTestAgentInstanceStore(t)
			inst := agentinstance.Instance{ID: "selected", OwnerSessionID: "parent-session", TargetID: "t1", AgentType: "claude", PermissionPolicy: "deny-all"}
			run := task.TaskRun{ID: "task-selected", Mode: task.ModePersistent, AgentInstanceID: inst.ID, ParentSessionID: inst.OwnerSessionID,
				TargetID: inst.TargetID, Status: tc.state, PermissionPolicy: task.PolicyDenyAll, IsolationMode: task.IsolationPrivateHome}
			if tc.name == "wrong-parent" {
				run.ParentSessionID = "other"
			}
			if tc.name == "wrong-owner" {
				inst.OwnerSessionID = "other"
			}
			if tc.name == "archived" {
				inst.Status = agentinstance.StatusArchived
			}
			if _, err := r.instances.Put(inst); err != nil {
				t.Fatal(err)
			}
			r.index.put(run.ID, taskPlacement{TargetID: "t1"})
			raw, _ := json.Marshal(run)
			var steer, submit, cancel int
			base := hub.routeFn
			hub.routeFn = func(target, method string, in interface{}) (*pb.TunnelMsg, error) {
				switch method {
				case pb.TaskMethodGet:
					return respJSON(t, &pb.GetSubtaskResponse{TaskJson: raw}), nil
				case pb.TaskMethodBackgroundSteer:
					steer++
					req := in.(*pb.UpdateBackgroundTaskRequest)
					if req.TaskId != run.ID || req.ParentSessionId != run.ParentSessionID || req.Text != "more" {
						t.Fatal(req)
					}
					if tc.receipt == "unknown" {
						return nil, context.DeadlineExceeded
					}
					receipt := &pb.UpdateBackgroundTaskResponse{AgentInstanceId: inst.ID, TaskId: run.ID, Delivery: tc.receipt}
					if tc.receipt == "wrong" {
						receipt.Delivery = "unavailable"
						receipt.TaskId = "other"
					}
					return respJSON(t, receipt), nil
				case pb.TaskMethodCancel:
					cancel++
					if in.(*pb.CancelSubtaskRequest).Id != run.ID {
						t.Fatal(in)
					}
					return respJSON(t, &pb.CancelSubtaskResponse{Ok: true}), nil
				case pb.TaskMethodSubmit:
					submit++
				}
				return base(target, method, in)
			}
			req := &pb.UpdateBackgroundTaskRequest{TaskId: run.ID, ParentSessionId: "parent-session", Action: tc.action, Text: "more"}
			if tc.action == "cancel" {
				req.Text = ""
			}
			out, err := r.UpdateBackgroundTask(t.Context(), req)
			if (err != nil) != (tc.delivery == "") || out.GetDelivery() != tc.delivery ||
				steer != tc.wantSteer || submit != tc.wantSubmit || cancel != tc.wantCancel {
				t.Fatalf("out=%v err=%v steer/submit/cancel=%d/%d/%d", out, err, steer, submit, cancel)
			}
			if submit > 0 && (got.Task != "more" || got.ParentTurnID != "parent-turn" || got.AgentInstanceID != inst.ID ||
				got.Isolation != task.IsolationPrivateHome || got.PermissionPolicy != task.PolicyDenyAll || got.Blocking || out.TaskId != "task-1") {
				t.Fatalf("lost continuation settings: %+v", got)
			}
		})
	}
}

func TestBackgroundRequiresCurrentSessionCredential(t *testing.T) {
	store, id, owner, _ := authzTestPrincipals(t)
	hub := &fakeRouterHub{targets: isolatingTargets("t1", "t2")}
	hub.targets[0].Sessions = []*pb.Session{{Id: "p", Name: "parent", LaunchId: "launch-1", ExecutionIdentity: principal.ToProtoIdentity(id)},
		{Id: "other", Name: "other", LaunchId: "launch-2", ExecutionIdentity: principal.ToProtoIdentity(id)}}
	r := newTaskRouter(hub, nil, newTaskIndex(), nil)
	r.principals = store
	cred, err := store.IssueAgentCredential(owner.ID, "launch-1", principal.AgentCredentialTTL)
	if err != nil {
		t.Fatal(err)
	}
	ctx := actorCtx(cred.Token)
	calls := 0
	hub.routeFn = func(target, method string, in interface{}) (*pb.TunnelMsg, error) {
		calls++
		if method != pb.TaskMethodBackgroundList || in.(*pb.ListSubtasksRequest).BackgroundParentSessionId != "p" {
			t.Fatal(method, in)
		}
		if target == "t2" {
			return nil, context.DeadlineExceeded
		}
		raw, _ := json.Marshal(task.BackgroundRun{ID: "task", ParentSessionID: "p", AgentInstanceID: "i", ExecutionIdentity: id})
		return respJSON(t, &pb.ListSubtasksResponse{TasksJson: [][]byte{raw}}), nil
	}
	for _, c := range []context.Context{ctx, authlessCtx()} {
		_, err := r.ListSubtasks(c, &pb.ListSubtasksRequest{BackgroundParentSessionId: "other"})
		if status.Code(err) != codes.PermissionDenied {
			t.Fatal(err)
		}
		_, err = r.UpdateBackgroundTask(c, &pb.UpdateBackgroundTaskRequest{ParentSessionId: "other", TaskId: "task", Action: "cancel"})
		if status.Code(err) != codes.PermissionDenied {
			t.Fatal(err)
		}
	}
	if calls != 0 {
		t.Fatal("cross-session lookup reached the Runtime")
	}
	list, err := r.ListSubtasks(ctx, &pb.ListSubtasksRequest{BackgroundParentSessionId: "p"})
	if err != nil || len(list.TasksJson) != 1 || list.GetReportingRuntimes() != 1 || list.ConnectedRuntimes != 2 {
		t.Fatal(list, err)
	}
	if p, ok := r.index.get("task"); !ok || p.TargetID != "t1" || p.ParentSessionID != "p" {
		t.Fatal("missing recovered route")
	}
}

func TestBackgroundFollowupRequiresOriginalRuntime(t *testing.T) {
	var spec task.Spec
	hub := parentExecutionHub(t, &spec, "")
	r := newParentExecutionRouter(t, hub, nil)
	r.instances = newTestAgentInstanceStore(t)
	inst := agentinstance.Instance{ID: "pinned", OwnerSessionID: "parent-session", TargetID: "busy", AgentType: "claude"}
	if _, err := r.instances.Put(inst); err != nil {
		t.Fatal(err)
	}
	calls := 0
	r.sched = &fakeScheduler{acquireFn: func(req registry.ScheduleRequest) (*registry.Placement, error) {
		calls++
		if req.RequiredTargetID != "busy" {
			t.Fatalf("follow-up could switch runtime: %+v", req)
		}
		return nil, registry.ErrNoCapacityAnywhere
	}}
	submit := func(parent string) codes.Code {
		raw, _ := json.Marshal(task.Spec{AgentInstanceID: inst.ID, ParentSessionID: parent, Task: "continue", Mode: task.ModePersistent})
		_, err := r.SubmitSubtask(t.Context(), &pb.SubmitSubtaskRequest{SpecJson: raw})
		return status.Code(err)
	}
	if got := submit(""); got != codes.PermissionDenied {
		t.Fatalf("changed owner: %v", got)
	}
	if got := submit(inst.OwnerSessionID); got != codes.ResourceExhausted || calls != 1 || spec.Task != "" {
		t.Fatalf("status=%v calls=%d spec=%+v", got, calls, spec)
	}
}

func TestBackgroundTaskSubmitHonorsNotificationAndLifecycleChoices(t *testing.T) {
	off := false
	for _, tc := range []struct {
		name                      string
		enabled, prefer, blocking bool
		mode                      task.Mode
		notify                    *bool
		want                      bool
	}{
		{"default", true, true, false, "", nil, true},
		{"one-off", true, true, false, task.ModeEphemeral, nil, false},
		{"blocking", true, true, true, "", nil, false},
		{"legacy-client", true, false, false, "", nil, false},
		{"disabled", false, true, false, "", nil, false},
		{"silent", true, true, false, "", &off, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var spec task.Spec
			hub := parentExecutionHub(t, &spec, "")
			// A missing id in the synthetic response avoids launching a
			// notification goroutine unrelated to admission.
			route := hub.routeFn
			hub.routeFn = func(target, method string, payload interface{}) (*pb.TunnelMsg, error) {
				result, err := route(target, method, payload)
				if method == pb.TaskMethodSubmit && err == nil {
					return respJSON(t, &pb.SubmitSubtaskResponse{TaskJson: []byte("{}")}), nil
				}
				return result, err
			}
			router := newParentExecutionRouter(t, hub, nil)
			router.parentNotify = &parentNotifier{enabled: func() bool { return tc.enabled }}
			data, _ := json.Marshal(task.Spec{Agent: "claude", Task: "work", ParentSessionID: "parent-session", Mode: tc.mode, Blocking: tc.blocking, NotifyParent: tc.notify})
			_, err := router.SubmitSubtask(t.Context(), &pb.SubmitSubtaskRequest{SpecJson: data, PreferPersistent: tc.prefer})
			if err != nil || (spec.Mode == task.ModePersistent) != tc.want || (spec.AgentInstanceID != "") != tc.want || spec.ParentTurnID != "parent-turn" {
				t.Fatalf("spec=%+v err=%v", spec, err)
			}
		})
	}
}

func TestParentNotifyStopsOnArchivedSession(t *testing.T) {
	f := &notifyFixture{status: task.StatusCancelled}
	router := newNotifyRouter(t, f, true, "")
	router.hub.(*fakeRouterHub).targets[0].Sessions[0].State = "archived"
	run, _ := router.readTaskRun(t.Context(), "task-1")
	router.deliverParentNotify(t.Context(), run)
	if len(f.submits) != 0 {
		t.Fatal("archived parent was woken")
	}
}
