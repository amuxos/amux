package hub

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/amuxos/amux/internal/agentprofile"
	"github.com/amuxos/amux/internal/coordinator"
	"github.com/amuxos/amux/internal/task"
	pb "github.com/amuxos/amux/internal/transport/pbgen"
	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// A decision belongs to a single input of a specific Turn. Several inputs may
// be steered into that Turn. Never key a mutation by the last active run.
type decision struct {
	parent, turn, launch string
	expires              time.Time
	view                 coordinator.View
	claimed              bool
	receipt              []byte
	digest               [32]byte
}

type decisionBook struct {
	mu      sync.Mutex
	tickets map[string]*decision
	history map[string][]string
}

type actionReceipt struct {
	Action   string            `json:"action"`
	Delivery string            `json:"delivery"`
	Task     string            `json:"-"` // internal prerequisite linkage, never a user-facing handle
	Profile  string            `json:"profile,omitempty"`
	Text     string            `json:"text,omitempty"`
	Runs     []coordinator.Run `json:"runs,omitempty"`
	Partial  bool              `json:"partial,omitempty"`
}

func limitText(text string, n int) string {
	chars := []rune(text)
	if len(chars) > n {
		return string(chars[:n]) + "…"
	}
	return text
}

func candidates(active string, profiles []agentprofile.Profile) (string, string, []coordinator.Profile) {
	active = strings.SplitN(active, "@", 2)[0]
	if active == "" {
		active = agentprofile.DefaultProfileRef
	}
	if builtin, ok := agentprofile.ResolveBuiltin(active); ok {
		active = builtin.Ref()
		if builtin.Extends != "" && agentprofile.BuiltinNamespace+"/"+builtin.Extends == agentprofile.DefaultProfileRef {
			active = agentprofile.DefaultProfileRef
		}
	}
	mode := "preferred"
	if active == agentprofile.DefaultProfileRef {
		mode = "auto"
	}
	sort.Slice(profiles, func(i, j int) bool { return profiles[i].Ref() < profiles[j].Ref() })
	var list []coordinator.Profile
	var selected *coordinator.Profile
	for _, p := range profiles {
		if agentprofile.IsManagedEvaluationProfileRef(p.Ref()) {
			continue
		}
		c := coordinator.Profile{Ref: p.Ref(), Description: limitText(strings.Join(strings.Fields(p.Description), " "), 160)}
		for _, skill := range p.Skills {
			if len(c.Skills) >= 8 {
				break
			}
			c.Skills = append(c.Skills, limitText(skill, 64))
		}
		if p.Ref() == active {
			selected = &c
			if p.RoutingMode != "" {
				mode = p.RoutingMode
			}
		}
		list = append(list, c)
	}
	if selected == nil {
		// A missing or development profile must not silently switch to another expert.
		return active, "fixed", nil
	}
	if mode == "fixed" {
		list = []coordinator.Profile{*selected}
	}
	return active, mode, list
}

func (r *taskRouter) decisionView(ctx context.Context, p parentSessionContext, text string) (coordinator.View, error) {
	profiles, discoverErr := availableHubAgentProfiles()
	current, mode, catalog := candidates(p.Profile, profiles)
	view := coordinator.View{Current: current, Mode: mode, Profiles: catalog, Message: text, Partial: discoverErr != nil}
	if len(catalog) == 0 {
		return view, status.Error(codes.FailedPrecondition, "current profile unavailable")
	}
	runs, err := r.ListSubtasks(ctx, &pb.ListSubtasksRequest{BackgroundParentSessionId: p.SessionID})
	if err != nil {
		return view, err
	}
	view.Partial = view.Partial || runs.GetReportingRuntimes() == 0 || runs.GetReportingRuntimes() != runs.ConnectedRuntimes
	goals := map[string]string{}
	var recent []task.BackgroundRun
	for _, raw := range runs.TasksJson {
		var row task.BackgroundRun
		if json.Unmarshal(raw, &row) != nil || row.ParentSessionID != p.SessionID || row.AgentInstanceID == "" || row.ID == "" {
			return view, status.Error(codes.Internal, "invalid task projection")
		}
		if _, ok := goals[row.AgentInstanceID]; !ok {
			goals[row.AgentInstanceID] = row.Preview
		}
		recent = append(recent, row)
	}
	sort.SliceStable(recent, func(i, j int) bool {
		a, b := recent[i], recent[j]
		if a.Status.IsTerminal() != b.Status.IsTerminal() {
			return !a.Status.IsTerminal()
		}
		return a.RequestedAt.After(b.RequestedAt)
	})
	for i, row := range recent {
		if i >= 32 {
			if !row.Status.IsTerminal() {
				view.Partial = true
			}
			break
		}
		step := row.Preview
		if step == goals[row.AgentInstanceID] {
			step = ""
		}
		view.Runs = append(view.Runs, coordinator.Run{ID: row.ID, Instance: row.AgentInstanceID, Goal: goals[row.AgentInstanceID], Step: step, Open: !row.Status.IsTerminal(), Status: string(row.Status)})
	}
	return view, nil
}

func (b *decisionBook) issue(p parentSessionContext, turn *pb.ActiveTurnResponse, v coordinator.View) *pb.CoordinateResponse {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.tickets == nil {
		b.tickets = make(map[string]*decision)
		b.history = make(map[string][]string)
	}
	now := time.Now()
	for id, d := range b.tickets {
		if !d.expires.After(now) {
			delete(b.tickets, id)
		}
	}
	if len(b.tickets) >= 1024 {
		return nil
	}
	v.History = append([]string(nil), b.history[p.SessionID]...)
	id := uuid.NewString()
	data, _ := json.Marshal(v)
	if len(data) > 64<<10 {
		return nil
	}
	b.tickets[id] = &decision{parent: p.SessionID, turn: turn.TurnId, launch: turn.LaunchId, expires: now.Add(10 * time.Minute), view: v}
	return &pb.CoordinateResponse{DecisionId: id, ContextJson: data}
}

type coordinatorTurnKey struct{}

func (r *taskRouter) Coordinate(ctx context.Context, req *pb.CoordinateRequest) (*pb.CoordinateResponse, error) {
	if r.parentNotify == nil || !r.parentNotify.isEnabled() {
		return nil, status.Error(codes.FailedPrecondition, "coordination disabled")
	}
	p, err := r.backgroundParent(ctx, req.ParentSessionId)
	if err != nil {
		return nil, err
	}
	if p.Archived {
		return nil, status.Error(codes.FailedPrecondition, "parent archived")
	}
	active, err := r.activeParentTurn(ctx, p)
	if err != nil {
		return nil, err
	}
	if !active.Active || active.TurnId == "" || (req.TurnId != "" && req.TurnId != active.TurnId) {
		return nil, status.Error(codes.FailedPrecondition, "inactive decision turn")
	}
	if req.CompletedTaskId != "" {
		if req.TurnId == "" || req.Text != "" || req.DecisionId != "" || len(req.PlanJson) > 0 {
			return nil, status.Error(codes.InvalidArgument, "invalid notification")
		}
		return r.releaseDependents(context.WithValue(ctx, coordinatorTurnKey{}, active.TurnId), p, req.CompletedTaskId), nil
	}
	b := &r.decisions
	if req.DecisionId == "" {
		if req.TurnId == "" || strings.TrimSpace(req.Text) == "" || len(req.Text) > 32<<10 || len(req.PlanJson) != 0 {
			return nil, status.Error(codes.InvalidArgument, "invalid preparation")
		}
		view, err := r.decisionView(ctx, p, req.Text)
		if err != nil {
			return nil, err
		}
		resp := b.issue(p, active, view)
		if resp == nil {
			return nil, status.Error(codes.ResourceExhausted, "too many active decisions")
		}
		return resp, nil
	}
	b.mu.Lock()
	d := b.tickets[req.DecisionId]
	if d == nil || d.parent != p.SessionID || d.turn != active.TurnId || d.launch != active.LaunchId || time.Now().After(d.expires) {
		b.mu.Unlock()
		return nil, status.Error(codes.PermissionDenied, "expired or mismatched decision")
	}
	digest := sha256.Sum256(req.PlanJson)
	if d.claimed {
		prior := d.receipt
		same := d.digest == digest
		b.mu.Unlock()
		if prior != nil && same {
			return &pb.CoordinateResponse{ReceiptJson: prior}, nil
		}
		return nil, status.Error(codes.AlreadyExists, "decision already claimed")
	}
	plan, err := coordinator.Decode(req.PlanJson, d.view)
	if err != nil {
		b.mu.Unlock()
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	d.claimed = true
	d.digest = digest
	b.mu.Unlock()
	ctx = context.WithValue(ctx, coordinatorTurnKey{}, d.turn)
	receipts := make([]actionReceipt, 0, len(plan.Actions))
	kinds := make([]string, 0, len(plan.Actions))
	for _, a := range plan.Actions {
		result := r.applyDecision(ctx, p, d.view, a, receipts)
		receipts = append(receipts, result)
		kinds = append(kinds, a.Kind+"="+result.Delivery)
		if result.Delivery == "unconfirmed" || result.Delivery == "rejected" {
			for _, skipped := range plan.Actions[len(receipts):] {
				receipts = append(receipts, actionReceipt{Action: skipped.Kind, Delivery: "not_attempted"})
			}
			break
		}
	}
	raw, _ := json.Marshal(receipts)
	b.mu.Lock()
	d.receipt = raw
	if len(b.history) >= 1024 && b.history[p.SessionID] == nil {
		for id := range b.history {
			delete(b.history, id)
			break
		}
	}
	entry := limitText(strings.Join(strings.Fields(task.NewRedactor().String(d.view.Message)), " "), 180) + " → " + strings.Join(kinds, ",")
	h := append(b.history[p.SessionID], entry)
	if len(h) > 12 {
		h = append([]string(nil), h[len(h)-12:]...)
	}
	b.history[p.SessionID] = h
	d.view = coordinator.View{} // release request and profile data after recording a receipt
	b.mu.Unlock()
	return &pb.CoordinateResponse{ReceiptJson: raw}, nil
}

func (r *taskRouter) applyDecision(ctx context.Context, p parentSessionContext, view coordinator.View, a coordinator.Action, prior []actionReceipt) actionReceipt {
	out := actionReceipt{Action: a.Kind, Delivery: "unconfirmed"}
	switch a.Kind {
	case "answer", "clarify":
		out.Delivery = "foreground"
		out.Text = a.Text
	case "status":
		out.Delivery = "read"
		out.Partial = view.Partial
		for _, row := range view.Runs {
			if a.Target == "" || row.ID == a.Target {
				row.ID = ""
				row.Instance = ""
				out.Runs = append(out.Runs, row)
			}
		}
	case "create":
		out.Profile = a.Profile
		if len(a.After) > 0 {
			return r.holdDependent(p, a, prior)
		}
		spec := task.Spec{Agent: a.Profile, Runtime: p.AgentType, Task: a.Text, ParentSessionID: p.SessionID, Mode: task.ModePersistent, AgentInstanceID: "agent-" + uuid.NewString()}
		if a.Once {
			spec.AgentInstanceID = ""
			spec.Mode = task.ModeEphemeral
		}
		data, _ := json.Marshal(spec)
		accepted, err := r.SubmitSubtask(ctx, &pb.SubmitSubtaskRequest{SpecJson: data})
		if err == nil && accepted != nil {
			out.Task = taskIDFromJSON(accepted.TaskJson)
			if out.Task != "" {
				out.Delivery = "submitted"
			}
		} else if status.Code(err) == codes.InvalidArgument || status.Code(err) == codes.PermissionDenied {
			out.Delivery = "rejected"
		}
	case "correct", "append", "cancel":
		text := a.Text
		if a.Kind == "cancel" {
			text = ""
		}
		result, err := r.UpdateBackgroundTask(ctx, &pb.UpdateBackgroundTaskRequest{ParentSessionId: p.SessionID, TaskId: a.Target, Action: a.Kind, Text: text})
		if err == nil && result.GetDelivery() != "" {
			out.Delivery = result.Delivery
			out.Task = result.TaskId
		}
	}
	return out
}

func checkDecisionTurn(ctx context.Context, actual string) error {
	if turn, ok := ctx.Value(coordinatorTurnKey{}).(string); ok && turn != actual {
		return status.Error(codes.FailedPrecondition, "decision turn changed")
	}
	return nil
}

func (r *taskRouter) forgetConversation(id string) {
	b := &r.decisions
	b.mu.Lock()
	delete(b.history, id)
	for key, d := range b.tickets {
		if d.parent == id {
			delete(b.tickets, key)
		}
	}
	b.mu.Unlock()
	if n := r.parentNotify; n != nil {
		n.mu.Lock()
		changed := false
		for key, d := range n.dependents {
			if d.Parent == id {
				delete(n.dependents, key)
				changed = true
			}
		}
		if changed {
			n.saveLocked()
		}
		n.mu.Unlock()
	}
}
