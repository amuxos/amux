package bridge

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/amuxos/amux/internal/bridge/threadcontext"
	pb "github.com/amuxos/amux/internal/transport/pbgen"
)

func TestTopicParticipantsFollowUps(t *testing.T) {
	for _, tc := range []struct {
		chatType       string
		bots           int
		secondMentions bool
	}{
		{"group", 1, false},
		{"topic_group", 3, true},
		{"group", 0, true},
	} {
		t.Run(tc.chatType, func(t *testing.T) {
			b, hub := newBridgeForInputTest(t)
			b.secrets = &Secrets{OpenId: "owner", BotOpenId: "ou_bot", BotName: "Helper"}
			setSharedWorkspace(t, b, "chat")
			setBridgeTestBotDefaultAgent(t, b, "builtin/codex")
			hub.targets = []*pb.Target{{Id: "target-1", Name: "local"}}
			b.chatBotCountLookup = func(context.Context, string) (int, error) {
				if tc.bots == 0 {
					return 0, errors.New("unknown bot count")
				}
				return tc.bots, nil
			}
			ctx := context.Background()
			root := feishuMessageEvent(tc.chatType, "chat", "root", "alice", "@_bot start")
			addStructuredBotMention(root, "@_bot", "Helper", "ou_bot")
			if err := b.handleMessage(ctx, root); err != nil {
				t.Fatal(err)
			}
			if len(hub.routes) != 2 || hub.routes[0].method != "Run" || hub.routes[1].method != "Submit" {
				t.Fatalf("initial routes = %+v", hub.routes)
			}
			session := hub.routes[0].payload.(*pb.RunRequest).Name
			hub.listResp = &pb.ListResponse{Sessions: []*pb.Session{{Name: session, State: "running"}}}
			reply := func(id, user string, at, submit bool) {
				t.Helper()
				b.setTurnActive("root", false)
				before := len(hub.routes)
				text := id
				if at {
					text = "@_bot " + id
				}
				ev := feishuThreadReplyEvent(tc.chatType, "chat", id, "root", user, text)
				if at {
					addStructuredBotMention(ev, "@_bot", "Helper", "ou_bot")
				}
				if err := b.handleMessage(ctx, ev); err != nil {
					t.Fatal(err)
				}
				got := hub.routes[before:]
				if !submit {
					if len(got) != 0 {
						t.Fatalf("%s: unexpected routes %+v", id, got)
					}
					return
				}
				if len(got) != 1 || got[0].method != "Submit" {
					t.Fatalf("%s: expected one Submit, got %+v", id, got)
				}
				req := got[0].payload.(*pb.SubmitRequest)
				if req.Name != session || !strings.Contains(req.Text, id) || strings.Contains(req.Text, "@_bot") {
					t.Fatalf("%s: wrong submission %+v", id, req)
				}
			}
			if err := b.handleMessage(ctx, feishuBotMessageEvent(tc.chatType, "chat", "root", "output", "ou_bot", "response")); err != nil {
				t.Fatal(err)
			}
			reply("solo", "alice", false, true)
			reply("solo", "alice", false, false)
			reply("solo-again", "alice", false, true)
			reply("second", "bob", tc.secondMentions, tc.secondMentions)
			reply("creator-discussion", "alice", false, false)
			reply("member-discussion", "bob", false, false)
			reply("member-request", "bob", true, true)
			reply("still-discussion", "alice", false, false)
			reply("creator-request", "alice", true, true)
		})
	}
}

func TestTopicParticipantsSurviveRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "bridge.db")
	start := func() (*Bridge, *bridgeTestHub) {
		b, h := newBridgeForInputTest(t)
		db, err := openBridgeDB(path)
		if err != nil {
			t.Fatal(err)
		}
		b.db = db
		b.threadContext = nil
		b.secrets = &Secrets{OpenId: "owner", BotOpenId: "bot"}
		t.Cleanup(func() { _ = db.Close() })
		return b, h
	}
	b, _ := start()
	setSharedWorkspace(t, b, "oc-workspace")
	insertActiveChat(t, b.db)
	if err := b.handleMessage(ctx, feishuThreadReplyEvent("group", "oc-workspace", "msg-b", "root-1", "other", "discussion")); err != nil {
		t.Fatal(err)
	}
	if err := b.db.Close(); err != nil {
		t.Fatal(err)
	}
	b, h := start()
	if err := b.handleMessage(ctx, feishuThreadReplyEvent("group", "oc-workspace", "msg-a", "root-1", "open-1", "discussion")); err != nil {
		t.Fatal(err)
	}
	if len(h.routes) != 0 {
		t.Fatalf("multi-user topic reopened as solo: %+v", h.routes)
	}
	if err := b.db.UpsertChat(LarkChat{BridgeId: b.currentBridgeId(), ChatID: "oc-workspace", RootMsgID: "other-root", OpenId: "open-1", TargetID: "sb-1", SessionName: "s1"}); err != nil {
		t.Fatal(err)
	}
	if err := b.handleMessage(ctx, feishuThreadReplyEvent("group", "oc-workspace", "msg-new", "other-root", "open-1", "continue")); err != nil {
		t.Fatal(err)
	}
	if len(h.routes) != 1 || h.routes[0].method != "Submit" {
		t.Fatalf("independent topic blocked: %+v", h.routes)
	}
}

func TestTopicParticipantsFromExistingHistory(t *testing.T) {
	for _, event := range []threadcontext.EventType{threadcontext.EventTypeHumanMessage, threadcontext.EventTypeUserRequest, threadcontext.EventTypeAgentOutput} {
		t.Run(string(event), func(t *testing.T) {
			b, h := newBridgeForInputTest(t)
			b.secrets = &Secrets{OpenId: "owner", BotOpenId: "bot"}
			ctx := context.Background()
			setSharedWorkspace(t, b, "oc-workspace")
			insertActiveChat(t, b.db)
			if _, err := b.db.db.Exec("UPDATE lark_chats SET multi_user_topic=NULL"); err != nil {
				t.Fatal(err)
			}
			actor := "human"
			if event == threadcontext.EventTypeAgentOutput {
				actor = "agent"
			}
			if err := b.threadContext.RecordEvent(ctx, threadcontext.ThreadEvent{BridgeId: b.currentBridgeId(), ChatID: "oc-workspace", RootMsgID: "root-1", MessageID: "historical", ActorType: actor, ActorID: "other", EventType: event, Text: "hello"}); err != nil {
				t.Fatal(err)
			}
			if err := b.handleMessage(ctx, feishuThreadReplyEvent("group", "oc-workspace", "msg-a", "root-1", "open-1", "continue")); err != nil {
				t.Fatal(err)
			}
			if got := len(h.routes) > 0; got != (actor == "agent") {
				t.Fatalf("submit = %v after %s", got, event)
			}
		})
	}
}

func TestTopicParticipantsOtherBotMention(t *testing.T) {
	b, h := newBridgeForInputTest(t)
	b.secrets = &Secrets{OpenId: "owner", BotOpenId: "bot", BotName: "Helper"}
	setSharedWorkspace(t, b, "oc-workspace")
	insertActiveChat(t, b.db)
	ctx := context.Background()
	for _, sender := range []string{"open-1", "other"} {
		ev := feishuThreadReplyEvent("group", "oc-workspace", "at-"+sender, "root-1", sender, "@_peer message")
		addStructuredBotMention(ev, "@_peer", "Peer", "peer-bot")
		if err := b.handleMessage(ctx, ev); err != nil {
			t.Fatal(err)
		}
		if len(h.routes) != 0 {
			t.Fatalf("routed message addressed to a different bot: %+v", h.routes)
		}
		ev = feishuThreadReplyEvent("group", "oc-workspace", "after-"+sender, "root-1", "open-1", "follow-up")
		if err := b.handleMessage(ctx, ev); err != nil {
			t.Fatal(err)
		}
		if got := len(h.routes) > 0; got != (sender == "open-1") {
			t.Fatalf("submit = %t after %s addressed another bot", got, sender)
		}
		b.setTurnActive("root-1", false)
		h.routes = nil
	}
}

func TestTopicParticipantsConcurrentReplies(t *testing.T) {
	b, h := newBridgeForInputTest(t)
	b.secrets = &Secrets{OpenId: "owner", BotOpenId: "bot"}
	setSharedWorkspace(t, b, "oc-workspace")
	insertActiveChat(t, b.db)
	ctx := context.Background()
	done := make(chan error, 3)
	for _, sender := range []string{"bob", "carol", "bob"} {
		go func() {
			done <- b.routeToSessionInChatWithMention(ctx, "oc-workspace", "root-1", "message-"+sender, sender, "discussion", botMentionInfo{})
		}()
	}
	for range 3 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if err := b.routeToSessionInChatWithMention(ctx, "oc-workspace", "root-1", "next", "open-1", "continue", botMentionInfo{}); err != nil {
		t.Fatal(err)
	}
	if len(h.routes) != 0 {
		t.Fatalf("unexpected routes: %+v", h.routes)
	}
}

func TestTopicParticipantsOwnerOnlyMultiBot(t *testing.T) {
	b, h := newBridgeForInputTest(t)
	b.secrets = &Secrets{OpenId: "open-1", BotOpenId: "bot"}
	b.chatBotCountLookup = func(context.Context, string) (int, error) { return 2, nil }
	if err := b.db.SetWorkspaceMode(b.currentBridgeId(), "oc-workspace", WorkspaceModeOwnerOnly); err != nil {
		t.Fatal(err)
	}
	insertActiveChat(t, b.db)
	ctx := context.Background()
	for _, sender := range []string{"unrelated", "open-1"} {
		ev := feishuThreadReplyEvent("group", "oc-workspace", "reply-"+sender, "root-1", sender, "continue")
		if err := b.handleMessage(ctx, ev); err != nil {
			t.Fatal(err)
		}
		if got := len(h.routes) > 0; got != (sender == "open-1") {
			t.Fatalf("submit = %t for %s", got, sender)
		}
	}
}
