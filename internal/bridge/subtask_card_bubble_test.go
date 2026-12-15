package bridge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/amuxos/amux/internal/agentui"
	"github.com/amuxos/amux/internal/config"
	pb "github.com/amuxos/amux/internal/transport/pbgen"
	lark "github.com/larksuite/oapi-sdk-go/v3"
)

const (
	subtaskBubbleChild = "885c55dc-498b-4de1-aeea-10c19eeff001"
	subtaskBubbleCOTID = "ct-task"
)

// subtaskBubbleHarness records what one task card sends to the native bubble
// API and to its card.
type subtaskBubbleHarness struct {
	mu         sync.Mutex
	server     *httptest.Server
	reject     bool
	dest       turnBubbleDestination
	events     []turnBubbleEvent
	abandoned  int
	activities []turnCardActivity
}

func newSubtaskBubbleHarness(t *testing.T) *subtaskBubbleHarness {
	t.Helper()
	h := &subtaskBubbleHarness{}
	h.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
			_, _ = w.Write([]byte(`{"code":0,"tenant_access_token":"tenant-token","expire":7200}`))
		case r.URL.Path == turnBubblePath && r.Method == http.MethodPost:
			var dest turnBubbleDestination
			_ = json.NewDecoder(r.Body).Decode(&dest)
			h.mu.Lock()
			h.dest = dest
			reject := h.reject
			h.mu.Unlock()
			if reject {
				_, _ = w.Write([]byte(`{"code":230001,"msg":"rejected"}`))
				return
			}
			_, _ = w.Write([]byte(`{"code":0,"data":{"cot_id":"` + subtaskBubbleCOTID + `","message_id":"om-bubble"}}`))
		case r.URL.Path == turnBubblePath && r.Method == http.MethodPut:
			var body struct {
				Events []turnBubbleEvent `json:"events"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			h.mu.Lock()
			h.events = append(h.events, body.Events...)
			h.mu.Unlock()
			_, _ = w.Write([]byte(`{"code":0}`))
		case r.URL.Path == turnBubblePath+"/complete/"+subtaskBubbleCOTID && r.Method == http.MethodPost:
			h.mu.Lock()
			h.abandoned++
			h.mu.Unlock()
			_, _ = w.Write([]byte(`{"code":0}`))
		default:
			t.Errorf("unexpected Feishu request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(h.server.Close)
	return h
}

func (h *subtaskBubbleHarness) record(activity turnCardActivity) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.activities = append(h.activities, activity)
}

func (h *subtaskBubbleHarness) snapshot() (turnBubbleDestination, []turnBubbleEvent, int, []turnCardActivity) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.dest, append([]turnBubbleEvent(nil), h.events...), h.abandoned, append([]turnCardActivity(nil), h.activities...)
}

// bridge wires a bubble-mode Bridge whose task card uses the harness server.
func (h *subtaskBubbleHarness) bridge(t *testing.T, reader *streamingSubtaskReader) *Bridge {
	t.Helper()
	backend := &orderedReplyBackend{
		create: func(string) (*replyCardHandle, error) {
			t.Error("task card created a second card")
			return nil, nil
		},
		createActivity: func(activity turnCardActivity) (*replyCardHandle, error) {
			h.record(activity)
			return &replyCardHandle{mode: replyCardModeCardKit}, nil
		},
		update: func(*replyCardHandle, string) error { return nil },
		updateActivity: func(_ *replyCardHandle, activity turnCardActivity) error {
			h.record(activity)
			return nil
		},
		finish: func(handle *replyCardHandle, _ string) error {
			handle.finished = true
			return nil
		},
	}
	b := &Bridge{
		client: lark.NewClient("subtask-bubble-test-app", "secret", lark.WithOpenBaseUrl(h.server.URL)),
		hub: &bridgeTestHub{targets: []*pb.Target{{Id: "target-1", Sessions: []*pb.Session{
			{Id: subtaskBubbleChild, Name: "task-child", EffectiveModel: "DeepSeek-V4-Pro"},
		}}}},
		subtasks: reader,
		subtaskCardPort: subtaskCardPort{
			subtaskCardBackend: func(*LarkChat) replyCardBackend { return backend },
		},
		sessionViewerBaseURL: "https://viewer.example",
		sessionViewerToken:   "viewer-secret",
	}
	b.ApplyLiveExperimentSettings(config.ExperimentsSettings{TurnProcessMode: config.FeishuTurnProcessBubble})
	return b
}

func subtaskBubbleReader(t *testing.T, pending bool, events ...subtaskEvent) (*streamingSubtaskReader, subtaskProgress) {
	t.Helper()
	startedAt := time.Now().Add(-time.Minute).UTC()
	running := `{"id":"task-1","agent_type":"codex","agent_profile":"team/reviewer","status":"running","task":"处理 index 停写","target_id":"target-1","child_session_name":"task-child","child_session_id":"` + subtaskBubbleChild + `","requested_at":"` + startedAt.Format(time.RFC3339Nano) + `","started_at":"` + startedAt.Format(time.RFC3339Nano) + `"}`
	reader := &streamingSubtaskReader{
		currentJSON: running,
		finalJSON:   `{"id":"task-1","agent_type":"codex","agent_profile":"team/reviewer","status":"succeeded","task":"处理 index 停写","target_id":"target-1","child_session_name":"task-child","child_session_id":"` + subtaskBubbleChild + `","result":{"summary":"已恢复写入"},"requested_at":"` + startedAt.Format(time.RFC3339Nano) + `","started_at":"` + startedAt.Format(time.RFC3339Nano) + `","finished_at":"` + time.Now().UTC().Format(time.RFC3339Nano) + `"}`,
		events:      events,
	}
	b := &Bridge{subtasks: reader}
	initial, ok := b.readSubtaskProgress(context.Background(), "task-1", time.Now())
	if !ok {
		t.Fatal("task metadata not decoded")
	}
	if pending {
		initial.Status = "pending"
		initial.TargetID, initial.ChildSessionID, initial.ChildSessionName = "", "", ""
	}
	return reader, initial
}

func subtaskBubbleToolEvents(now time.Time) []subtaskEvent {
	return []subtaskEvent{
		{TaskID: "task-1", Seq: 1, Kind: "status", Status: "running", At: now},
		{TaskID: "task-1", Seq: 2, Kind: "output", Output: []byte("正在检查索引状态"), At: now},
		{TaskID: "task-1", Seq: 3, Kind: "tool", TurnID: "child-turn", Tool: &agentui.ToolEvent{ID: "call-1", Name: "amux.task_get", Title: "读取任务", Status: "running"}, At: now},
		{TaskID: "task-1", Seq: 4, Kind: "tool", TurnID: "child-turn", Tool: &agentui.ToolEvent{ID: "call-1", Name: "amux.task_get", Title: "读取任务", Status: "completed"}, At: now},
		{TaskID: "task-1", Seq: 5, Kind: "status", Status: "succeeded", At: now},
		{TaskID: "task-1", Seq: 6, Kind: "result", Status: "succeeded", Result: &subtaskEventResult{Summary: "已恢复写入"}, At: now},
	}
}

// hasViewerLink reports whether the card carries the full-output button. The
// brand footer is always trailing and is not a link to the output.
func hasViewerLink(activity turnCardActivity) bool {
	for _, element := range activity.Trailing {
		if element.ElementID == "viewer_action" {
			return true
		}
	}
	return false
}

func bubbleEventFields(t *testing.T, events []turnBubbleEvent, kind string) []map[string]string {
	t.Helper()
	var fields []map[string]string
	for _, event := range events {
		if event.Type != kind {
			continue
		}
		var parsed map[string]string
		if err := json.Unmarshal([]byte(event.Content), &parsed); err != nil {
			t.Fatal(err)
		}
		fields = append(fields, parsed)
	}
	return fields
}

func TestSubtaskCardShowsProcessInNativeBubble(t *testing.T) {
	h := newSubtaskBubbleHarness(t)
	reader, initial := subtaskBubbleReader(t, false, subtaskBubbleToolEvents(time.Now().UTC())...)
	h.bridge(t, reader).watchSubtaskCard(
		context.Background(), &LarkChat{ChatID: "oc-topic", RootMsgID: "om_topic"}, initial, config.FeishuThinkingProcessExpanded,
	)

	dest, events, abandoned, activities := h.snapshot()
	// The bubble opens in the conversation's topic, as the parent Turn's does.
	if want := (turnBubbleDestination{ReceiveID: "oc-topic", OriginMessageID: "om_topic", ReplyInThread: true}); dest != want {
		t.Fatalf("bubble destination = %+v, want %+v", dest, want)
	}
	if abandoned != 0 {
		t.Fatalf("finished task abandoned its bubble %d times", abandoned)
	}
	// The child session is the bubble's thread and the TaskRun its run.
	started := bubbleEventFields(t, events, "RUN_STARTED")
	if len(started) != 1 || started[0]["threadId"] != subtaskBubbleChild || started[0]["runId"] != "task-1" {
		t.Fatalf("RUN_STARTED = %+v, want one run for the child session", started)
	}
	tools := bubbleEventFields(t, events, "TOOL_CALL_START")
	if len(tools) != 1 || tools[0]["toolCallId"] != "call-1" || tools[0]["title"] != "读取任务" {
		t.Fatalf("TOOL_CALL_START = %+v, want the task's tool call", tools)
	}
	narration := bubbleEventFields(t, events, "REASONING_MESSAGE_CONTENT")
	if len(narration) != 1 || narration[0]["delta"] != "正在检查索引状态" {
		t.Fatalf("REASONING_MESSAGE_CONTENT = %+v, want the output before the tool call", narration)
	}
	if finished := bubbleEventFields(t, events, "RUN_FINISHED"); len(finished) != 1 || finished[0]["status"] != "done" {
		t.Fatalf("RUN_FINISHED = %+v, want the task's terminal status", finished)
	}

	// The card keeps the status line, the task title and the result; the
	// process and the full-output link belong to the bubble.
	if len(activities) < 2 {
		t.Fatalf("card updates = %d, want the running and the final card", len(activities))
	}
	for i, activity := range activities {
		card := string(activity.JSON)
		if !strings.Contains(card, `"tag":"div"`) || !strings.Contains(card, cardKitExecutionSummaryID) {
			t.Fatalf("update %d: status is not a plain line: %s", i, card)
		}
		for _, process := range []string{"collapsible_panel", "处理过程", "执行记录", "读取任务", "amux.task_get", "正在检查索引状态"} {
			if strings.Contains(card, process) {
				t.Fatalf("update %d: card shows process %q: %s", i, process, card)
			}
		}
		if hasViewerLink(activity) {
			t.Fatalf("update %d: bubble card keeps the full-output link", i)
		}
	}
	if first := string(activities[0].JSON); !strings.Contains(first, "处理 index 停写") || !strings.Contains(first, "reviewer-885c55dc · ") {
		t.Fatalf("running card lost the task title or status: %s", first)
	}
	last := activities[len(activities)-1]
	if !last.Terminal || !strings.Contains(string(last.JSON), "最终结果") || !strings.Contains(string(last.JSON), "已恢复写入") {
		t.Fatalf("final card missing the task result: %s", last.JSON)
	}
}

func TestSubtaskCardBubbleReplaysCompletedTask(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		completedAtDiscovery bool
	}{
		{"already completed", true},
		{"completed during discovery", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newSubtaskBubbleHarness(t)
			reader, initial := subtaskBubbleReader(t, false, subtaskBubbleToolEvents(time.Now().UTC())...)
			// Even the metadata refresh on the replayed running event can
			// already return the final snapshot.
			reader.currentJSON = reader.finalJSON
			b := h.bridge(t, reader)
			if tc.completedAtDiscovery {
				var ok bool
				initial, ok = b.readSubtaskProgress(context.Background(), initial.ID, time.Now())
				if !ok || initial.Status != "succeeded" {
					t.Fatal("expected a completed task at discovery")
				}
			}
			b.watchSubtaskCard(context.Background(), &LarkChat{ChatID: "oc-topic", RootMsgID: "om_topic"}, initial, config.FeishuThinkingProcessExpanded)

			_, events, _, cards := h.snapshot()
			var sequence []string
			for _, event := range events {
				switch event.Type {
				case "REASONING_MESSAGE_CONTENT", "TOOL_CALL_START", "TOOL_CALL_RESULT", "RUN_FINISHED":
					sequence = append(sequence, event.Type)
				}
			}
			if strings.Join(sequence, " ") != "REASONING_MESSAGE_CONTENT TOOL_CALL_START TOOL_CALL_RESULT RUN_FINISHED" {
				t.Fatalf("unexpected replay order: %v", sequence)
			}
			if len(cards) == 0 || !strings.Contains(string(cards[len(cards)-1].JSON), "已恢复写入") {
				t.Fatal("missing final result")
			}
			for _, card := range cards {
				if tc.completedAtDiscovery && !card.Terminal {
					t.Fatal("completed card regressed to running during replay")
				}
				if strings.Contains(string(card.JSON), "读取任务") {
					t.Fatal("tool call was duplicated on the card")
				}
			}
		})
	}
}

func TestSubtaskCardBubbleIgnoresForeignEventsDuringReplay(t *testing.T) {
	h := newSubtaskBubbleHarness(t)
	events := subtaskBubbleToolEvents(time.Now().UTC())
	// A different task cannot supply narration, advance this cursor or end
	// this bubble. Only the final metadata supplies our own terminal status.
	events = append([]subtaskEvent{
		{TaskID: "task-2", Seq: 10, Kind: "output", Output: []byte("other task")},
		{TaskID: "task-2", Seq: 11, Kind: "status", Status: "failed"},
	}, events[:4]...)
	reader, initial := subtaskBubbleReader(t, false, events...)
	h.bridge(t, reader).watchSubtaskCard(
		context.Background(), &LarkChat{ChatID: "oc-topic", RootMsgID: "om_topic"}, initial, config.FeishuThinkingProcessExpanded,
	)
	_, replay, _, _ := h.snapshot()
	notes := bubbleEventFields(t, replay, "REASONING_MESSAGE_CONTENT")
	if len(notes) != 1 || notes[0]["delta"] != "正在检查索引状态" {
		t.Fatalf("unexpected narration: %v", notes)
	}
	if finished := bubbleEventFields(t, replay, "RUN_FINISHED"); len(finished) != 1 || finished[0]["status"] != "done" {
		t.Fatalf("unexpected terminal event: %v", finished)
	}
}

func TestSubtaskCardHiddenThinkingSurvivesBubbleRejection(t *testing.T) {
	h := newSubtaskBubbleHarness(t)
	h.reject = true
	reader, initial := subtaskBubbleReader(t, false, subtaskBubbleToolEvents(time.Now().UTC())...)
	h.bridge(t, reader).watchSubtaskCard(
		context.Background(), &LarkChat{ChatID: "oc-topic", RootMsgID: "om_topic"}, initial, config.FeishuThinkingProcessHidden,
	)

	_, _, _, cards := h.snapshot()
	if len(cards) == 0 {
		t.Fatal("no fallback card")
	}
	for _, card := range cards {
		if strings.Contains(string(card.JSON), "正在检查索引状态") {
			t.Fatal("fallback displayed hidden narration")
		}
	}
	last := string(cards[len(cards)-1].JSON)
	if !strings.Contains(last, "读取任务") || !strings.Contains(last, "已恢复写入") {
		t.Fatal("fallback lost the tool or final result")
	}
}

func TestSubtaskCardKeepsInlineProcessWhenBubbleUnavailable(t *testing.T) {
	h := newSubtaskBubbleHarness(t)
	h.reject = true
	reader, initial := subtaskBubbleReader(t, false, subtaskBubbleToolEvents(time.Now().UTC())...)
	h.bridge(t, reader).watchSubtaskCard(
		context.Background(), &LarkChat{ChatID: "oc-topic", RootMsgID: "om_topic"}, initial, config.FeishuThinkingProcessExpanded,
	)

	_, events, _, activities := h.snapshot()
	if len(events) != 0 {
		t.Fatalf("rejected bubble received events: %+v", events)
	}
	if len(activities) < 2 {
		t.Fatalf("card updates = %d, want the running and the final card", len(activities))
	}
	// Without the bubble the card is the only place that shows the process.
	last := activities[len(activities)-1]
	card := string(last.JSON)
	for _, want := range []string{"处理过程", "执行记录", "读取任务", "最终结果", "已恢复写入"} {
		if !strings.Contains(card, want) {
			t.Fatalf("inline card missing %q: %s", want, card)
		}
	}
	if !hasViewerLink(last) {
		t.Fatal("inline card lost the full-output link")
	}
}

func TestSubtaskCardBubbleHidesNarrationWithHiddenThinking(t *testing.T) {
	h := newSubtaskBubbleHarness(t)
	reader, initial := subtaskBubbleReader(t, false, subtaskBubbleToolEvents(time.Now().UTC())...)
	h.bridge(t, reader).watchSubtaskCard(
		context.Background(), &LarkChat{ChatID: "oc-topic", RootMsgID: "om_topic"}, initial, config.FeishuThinkingProcessHidden,
	)

	_, events, _, _ := h.snapshot()
	if narration := bubbleEventFields(t, events, "REASONING_MESSAGE_CONTENT"); len(narration) != 0 {
		t.Fatalf("hidden thinking leaked the narration: %+v", narration)
	}
	if tools := bubbleEventFields(t, events, "TOOL_CALL_START"); len(tools) != 1 {
		t.Fatalf("TOOL_CALL_START = %+v, want tool calls without thinking", tools)
	}
}

func TestSubtaskCardOpensBubbleWhenPendingTaskStarts(t *testing.T) {
	h := newSubtaskBubbleHarness(t)
	reader, initial := subtaskBubbleReader(t, true, subtaskBubbleToolEvents(time.Now().UTC())...)
	h.bridge(t, reader).watchSubtaskCard(
		context.Background(), &LarkChat{ChatID: "oc-topic", RootMsgID: "om_topic"}, initial, config.FeishuThinkingProcessExpanded,
	)

	dest, events, _, activities := h.snapshot()
	if dest.ReceiveID != "oc-topic" {
		t.Fatalf("pending task never opened its bubble once running: %+v", dest)
	}
	if finished := bubbleEventFields(t, events, "RUN_FINISHED"); len(finished) != 1 {
		t.Fatalf("RUN_FINISHED = %+v, want the task's terminal status", finished)
	}
	// A pending card already uses the bubble layout, so starting the task
	// does not change its style.
	for i, activity := range activities {
		if card := string(activity.JSON); !strings.Contains(card, `"tag":"div"`) || strings.Contains(card, "collapsible_panel") {
			t.Fatalf("update %d: pending or running card left the bubble layout: %s", i, card)
		}
	}
}

func TestSubtaskCardBubblePublishesToolCallBeforeNextTaskEvent(t *testing.T) {
	h := newSubtaskBubbleHarness(t)
	now := time.Now().UTC()
	// The stream stays open after the first event, as it does during a long
	// tool call.
	reader, initial := subtaskBubbleReader(t, false,
		subtaskEvent{TaskID: "task-1", Seq: 1, Kind: "tool", TurnID: "child-turn", Tool: &agentui.ToolEvent{ID: "call-1", Name: "amux.task_get", Title: "读取任务", Status: "running"}, At: now},
	)
	reader.updated = make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.bridge(t, reader).watchSubtaskCard(ctx, &LarkChat{ChatID: "oc-topic", RootMsgID: "om_topic"}, initial, config.FeishuThinkingProcessExpanded)
	}()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, events, _, _ := h.snapshot(); len(bubbleEventFields(t, events, "TOOL_CALL_START")) == 1 {
			break
		}
		if time.Now().After(deadline) {
			_, events, _, _ := h.snapshot()
			t.Fatalf("tool call waited for the next TaskEvent: %+v", events)
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
}

func TestSubtaskCardReturnsProcessToCardWhenWatchEndsEarly(t *testing.T) {
	h := newSubtaskBubbleHarness(t)
	now := time.Now().UTC()
	reader, initial := subtaskBubbleReader(t, false,
		subtaskEvent{TaskID: "task-1", Seq: 1, Kind: "output", Output: []byte("正在检查索引状态"), At: now},
		subtaskEvent{TaskID: "task-1", Seq: 2, Kind: "status", Status: "succeeded", At: now},
	)
	reader.updated = make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.bridge(t, reader).watchSubtaskCard(ctx, &LarkChat{ChatID: "oc-topic", RootMsgID: "om_topic"}, initial, config.FeishuThinkingProcessExpanded)
	}()
	// The first event is handled before the stream blocks on it.
	time.Sleep(300 * time.Millisecond)
	cancel()
	<-done

	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, events, abandoned, _ := h.snapshot(); abandoned == 1 {
			if finished := bubbleEventFields(t, events, "RUN_FINISHED"); len(finished) != 0 {
				t.Fatalf("abandoned task finished its bubble: %+v", finished)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("bubble of a still-running task was not closed")
		}
		time.Sleep(20 * time.Millisecond)
	}
	// The closed bubble no longer shows the process, so the card keeps it.
	_, _, _, activities := h.snapshot()
	if len(activities) == 0 {
		t.Fatal("task card was never rendered")
	}
	last := activities[len(activities)-1]
	if card := string(last.JSON); !strings.Contains(card, "处理过程") || !strings.Contains(card, "正在检查索引状态") {
		t.Fatalf("final card lost the process of the closed bubble: %s", card)
	}
	if !hasViewerLink(last) {
		t.Fatal("final card lost the full-output link")
	}
}
