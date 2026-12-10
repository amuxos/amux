package bridge

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/amuxos/amux/internal/i18n"
	"github.com/amuxos/amux/internal/principal"
	"github.com/amuxos/amux/internal/schedule"
	pb "github.com/amuxos/amux/internal/transport/pbgen"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
)

func enableBotUserIsolationForTest(t *testing.T, b *Bridge) {
	t.Helper()
	state, err := b.currentBotProfileState()
	if err != nil {
		t.Fatalf("currentBotProfileState: %v", err)
	}
	if _, err := b.db.CommitThreadBotSettingsWithModel(
		b.currentBridgeId(), state.Version, state.DefaultAgent, state.DefaultModelRef, true,
	); err != nil {
		t.Fatalf("CommitThreadBotSettingsWithModel: %v", err)
	}
	b.SetIsolationSupportChecker(func() (bool, string) { return true, "" })
	b.SetExecutionIdentityResolver(func(openID, _, _ string, _ bool) (LaunchIdentity, error) {
		return LaunchIdentity{
			Identity: &pb.ExecutionIdentity{
				IdentityMode:         string(principal.IdentityModeIdentified),
				EffectivePrincipalId: "principal-" + openID,
				IsolationBackend:     principal.BackendLinuxDAC,
			},
			LaunchID: "launch-" + openID,
		}, nil
	})
}

func TestIsolatedModeAllowsNonOwnerPrivateChatWithoutManagement(t *testing.T) {
	b, hub := newBridgeForInputTest(t)
	b.secrets = &Secrets{OpenId: "owner-open", BotName: "planner"}
	hub.targets = []*pb.Target{{
		Id:   "target-1",
		Name: "runtime-1",
	}}
	enableBotUserIsolationForTest(t, b)

	var dms []string
	b.dmNotice = func(_ context.Context, openID, text string) (string, string, error) {
		dms = append(dms, openID+":"+text)
		return "dm-msg", "", nil
	}
	b.threadNotice = func(context.Context, string, string) error { return nil }

	// 1. Entering P2P chat as non-owner should not send blocked text or owner welcome.
	memberOpen := "member-open"
	if err := b.handleP2PChatEntered(context.Background(), &larkim.P2ChatAccessEventBotP2pChatEnteredV1{
		Event: &larkim.P2ChatAccessEventBotP2pChatEnteredV1Data{
			OperatorId: &larkim.UserId{OpenId: &memberOpen},
		},
	}); err != nil {
		t.Fatalf("handleP2PChatEntered: %v", err)
	}
	if len(dms) != 0 {
		t.Fatalf("expected no DM on P2P enter in isolated mode, got %v", dms)
	}

	// 2. Sending normal task message in P2P launches an isolated session for member-open.
	if err := b.handleMessage(context.Background(), feishuMessageEvent("p2p", "oc-member-dm", "om-member-1", "member-open", "帮我排查日志")); err != nil {
		t.Fatalf("handleMessage non-owner private task: %v", err)
	}
	runs := groupTestRuns(hub)
	if len(runs) != 1 {
		t.Fatalf("expected 1 RunRequest for non-owner private chat, got %d (dms=%v)", len(runs), dms)
	}
	if runs[0].GetExecutionIdentity().GetEffectivePrincipalId() != "principal-member-open" {
		t.Fatalf("principal = %q, want principal-member-open", runs[0].GetExecutionIdentity().GetEffectivePrincipalId())
	}
	if runs[0].GetExecutionIdentity().GetIsolationBackend() != principal.BackendLinuxDAC {
		t.Fatalf("isolation backend = %q, want linux-dac", runs[0].GetExecutionIdentity().GetIsolationBackend())
	}

	// Session and management commands stay owner-only.
	notice := managementCopy("session.private.owner_command")
	for _, cmd := range []string{"/amux", "/run 帮我查日志", "/stop", "/new", "/model", "/workspace status", "/help", "/config", "默认用 builtin/codex"} {
		dms = nil
		beforeRuns := len(groupTestRuns(hub))
		if err := b.handleMessage(context.Background(), feishuMessageEvent("p2p", "oc-member-dm", "om-cmd-"+cmd, "member-open", cmd)); err != nil {
			t.Fatalf("handleMessage management cmd %q: %v", cmd, err)
		}
		if len(groupTestRuns(hub)) != beforeRuns {
			t.Fatalf("management cmd %q unexpectedly launched a session", cmd)
		}
		if len(dms) != 1 || !strings.Contains(dms[0], notice.For(i18n.English)) || !strings.Contains(dms[0], notice.For(i18n.Chinese)) {
			t.Fatalf("management cmd %q dms = %v, want bilingual notice", cmd, dms)
		}
	}
	if err := b.db.setManagementLocale(b.currentBridgeId(), memberOpen, "en"); err != nil {
		t.Fatal(err)
	}
	dms = nil
	if err := b.handleMessage(context.Background(), feishuMessageEvent("p2p", "oc-member-dm", "om-localized-cmd", memberOpen, "/stop")); err != nil {
		t.Fatal(err)
	}
	if len(dms) != 1 || dms[0] != memberOpen+":"+notice.For(i18n.English) {
		t.Fatalf("English command denial = %v", dms)
	}
}

func TestIsolatedPrivateChatRetainsPersonalSchedules(t *testing.T) {
	b, _ := newBridgeForInputTest(t)
	b.secrets = &Secrets{OpenId: "owner-open"}
	enableBotUserIsolationForTest(t, b)
	store, err := schedule.OpenStore(filepath.Join(t.TempDir(), "schedule.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	b.schedules = scheduleTestControl{store}
	var sent string
	b.dmInteractive = func(_ context.Context, user, card string) (string, string, error) {
		if user != "member-open" {
			t.Fatalf("personal schedule card recipient = %q", user)
		}
		sent = card
		return "member-card", "", nil
	}
	if err := b.handleMessage(context.Background(), feishuMessageEvent("p2p", "oc-member-dm", "om-amux", "member-open", "/amux")); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sent, "amux_member_schedule_summary") || !b.db.isPrivateManagementCard(b.currentBridgeId(), "member-open", "member-card") {
		t.Fatalf("private schedule card did not reach the non-owner: %s", sent)
	}
}

func TestNonIsolatedModeStillBlocksNonOwnerPrivateChat(t *testing.T) {
	b, hub := newBridgeForInputTest(t)
	b.secrets = &Secrets{OpenId: "owner-open", BotName: "planner"}
	hub.targets = []*pb.Target{{Id: "target-1", Name: "local"}}

	var dms []string
	b.dmNotice = func(_ context.Context, openID, text string) (string, string, error) {
		dms = append(dms, openID+":"+text)
		return "dm-msg", "", nil
	}
	b.threadNotice = func(context.Context, string, string) error { return nil }

	if err := b.handleMessage(context.Background(), feishuMessageEvent("p2p", "oc-member-dm", "om-member-1", "member-open", "hello")); err != nil {
		t.Fatalf("handleMessage: %v", err)
	}
	if len(groupTestRuns(hub)) != 0 {
		t.Fatalf("expected 0 sessions in non-isolated mode, got %d", len(groupTestRuns(hub)))
	}
	if len(dms) != 1 || !strings.Contains(dms[0], privateWorkspaceBlockedText()) {
		t.Fatalf("dms = %v, want %q", dms, privateWorkspaceBlockedText())
	}
}
