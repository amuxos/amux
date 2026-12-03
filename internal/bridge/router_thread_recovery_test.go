package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/amuxos/amux/internal/agentprofile"
	"github.com/amuxos/amux/internal/sessionlaunch"
	pb "github.com/amuxos/amux/internal/transport/pbgen"
)

type lostRunResponseHub struct {
	fakeSubmitHub
	persisted *pb.Session
	probes    int
}

func (h *lostRunResponseHub) ListTargets() []*pb.Target { return nil }

func (h *lostRunResponseHub) Route(_ context.Context, target, method string, _ interface{}) (*pb.TunnelMsg, error) {
	if target != "home" {
		return nil, errors.New("unexpected worker")
	}
	switch method {
	case "Run":
		return nil, context.DeadlineExceeded
	case "List":
		h.probes++
		raw, err := json.Marshal(&pb.ListResponse{Sessions: []*pb.Session{h.persisted}})
		return &pb.TunnelMsg{Payload: raw}, err
	default:
		return nil, errors.New("unexpected method")
	}
}

func TestFeishuRecoversExactLaunchAfterLostRunResponse(t *testing.T) {
	for _, tc := range []struct {
		launch, principal string
		want              bool
	}{
		{"launch-1", "owner", true},
		{"earlier-launch", "owner", false},
		{"launch-1", "other", false},
	} {
		t.Run(tc.launch+"-"+tc.principal, func(t *testing.T) {
			h := &lostRunResponseHub{persisted: &pb.Session{Name: "topic", State: "running", LaunchId: tc.launch, ExecutionIdentity: &pb.ExecutionIdentity{EffectivePrincipalId: tc.principal}}}
			b := &Bridge{hub: h, sessionStarter: sessionlaunch.New(h)}
			b.SetExecutionIdentityResolver(func(string, string, string, bool) (LaunchIdentity, error) {
				return LaunchIdentity{LaunchID: "launch-1", Identity: &pb.ExecutionIdentity{IdentityMode: "identified", EffectivePrincipalId: "owner"}}, nil
			})
			b.threadNotice = func(context.Context, string, string) error { return nil }
			ctx := withGroupLaunchPolicy(context.Background(), nil, true, false)
			ref, ok, err := b.runFeishuSession(ctx, "root", "chat", "author", "author", "home", "topic", "", agentprofile.LaunchProjection{AgentType: "pi"}, nil)
			if err != nil || ok != tc.want || h.probes != 1 || (ok && (ref.TargetID != "home" || ref.Name != "topic")) {
				t.Fatalf("ref=%+v ok=%v probes=%d err=%v", ref, ok, h.probes, err)
			}
		})
	}
}
