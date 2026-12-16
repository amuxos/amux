package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/amuxos/amux/internal/adapter"
	"github.com/amuxos/amux/internal/agentprofile"
	"github.com/amuxos/amux/internal/coordinator"
	"github.com/amuxos/amux/internal/session"
	"github.com/amuxos/amux/internal/transport"
	pb "github.com/amuxos/amux/internal/transport/pbgen"
	"github.com/amuxos/amux/internal/tunnel"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

const receiptRules = `[amux coordination receipt] The framework already processed this input. Do not run delegated work, resubmit, poll, or call task tools again. Briefly confirm only accepted actions in the user's language. Answer any separate answer items yourself. Clarify unresolved references. Report partial coverage, unknown delivery, rejected actions or skipped steps honestly. Never expose IDs. A waiting dependency is not complete. Data follows:
`

func eligibleInput(req *pb.SubmitRequest) bool {
	if !req.CoordinateInput || req.Control != "" || req.LocalExpertAuthoring || req.ExpectedAgentSessionId != "" {
		return false
	}
	if req.Source == session.SubtaskNoticeSource {
		return req.CompletedTaskId != ""
	}
	switch req.Source {
	case "", "lark", "feishu", "cli", "desktop", "web", "console", "webconsole", "tui":
	default:
		return false
	}
	text := strings.TrimSpace(req.Text)
	return (text != "" || len(req.Parts) > 0) && !strings.HasPrefix(text, "/") && !strings.Contains(text, "\n\n[amux-capability-context]")
}

// Coordinate at dispatch (not enqueue), after the timeline has established
// the authoritative Turn. Steering may race the terminal event. Never replay
// side effects when that input subsequently goes through the ordinary queue.
func (s *server) wireCoordinator(ctx context.Context, sess *session.Session, req *pb.SubmitRequest, input *session.UserInput) {
	if !eligibleInput(req) || !tunnel.IsTrustedSubmit(ctx) || s.coordinationAddr == "" || input.ImageCount() != 0 {
		return
	}
	var once sync.Once
	var guidance string
	text, completed := req.Text, req.CompletedTaskId
	if text == "" {
		text = input.Text()
	}
	input.Coordinate = func(ctx context.Context, turnID string) string {
		once.Do(func() { guidance = s.routeInput(ctx, sess.Snapshot(), turnID, text, completed) })
		return guidance
	}
}

func (s *server) routeInput(ctx context.Context, snap session.Snapshot, turnID, text, completed string) string {
	if snap.OwnerTaskId != "" || snap.AgentInstanceID != "" || turnID == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	token, _ := readSessionActorToken(s.amuxDir, snap.ID)
	if snap.ExecutionIdentity.Identified() && token == "" {
		return ""
	}
	if token != "" {
		ctx = metadata.AppendToOutgoingContext(ctx, "x-amux-actor-token", token)
	}
	if s.coordinationToken != "" {
		ctx = metadata.AppendToOutgoingContext(ctx, "x-amux-hub-token", s.coordinationToken)
	}
	opts := append([]grpc.DialOption{grpc.WithTransportCredentials(insecure.NewCredentials())}, transport.GRPCClientDialOptions()...)
	conn, err := grpc.NewClient("passthrough:///"+s.coordinationAddr, opts...)
	if err != nil {
		return ""
	}
	defer conn.Close()
	client := pb.NewAmuxTaskClient(conn)
	req := &pb.CoordinateRequest{ParentSessionId: snap.ID, TurnId: turnID}
	if completed != "" {
		req.CompletedTaskId = completed
	} else {
		req.Text = text
	}
	ticket, err := client.Coordinate(ctx, req)
	if err != nil {
		log.Warn().Str("session", snap.ID).Str("turn_id", turnID).Str("code", status.Code(err).String()).Msg("coordination.prepare_failed")
		return ""
	}
	if completed != "" {
		if len(ticket.ReceiptJson) > 0 {
			return receiptRules + string(ticket.ReceiptJson)
		}
		return ""
	}
	var view coordinator.View
	if ticket.DecisionId == "" || json.Unmarshal(ticket.ContextJson, &view) != nil {
		return ""
	}
	plan, ok := s.inferPlan(ctx, snap, ticket.ContextJson)
	if _, err := coordinator.Decode(plan, view); !ok || err != nil {
		log.Info().Str("session", snap.ID).Str("turn_id", turnID).Msg("coordination.session_model")
		// Native models never export their credentials. They can return the
		// identical structured plan through the active session's tool transport.
		return "[amux coordination request] Decide using this Session. For a quick question just answer. For any work or progress query submit the actions ONCE to amux.coordinate with decision_id=" + ticket.DecisionId + " and actions. Do not print a plan or use other task tools. Use the receipt to respond. 只用工作名称简短回复，不要提供或猜测编号、工具名或任何 ID，已受理的任务禁止重复提交。Decision schema and rules (use the tool instead of printing JSON): " + coordinator.Rules + "\n" + string(ticket.ContextJson)
	}
	resp, err := client.Coordinate(ctx, &pb.CoordinateRequest{ParentSessionId: snap.ID, TurnId: turnID, DecisionId: ticket.DecisionId, PlanJson: plan})
	if err != nil || len(resp.GetReceiptJson()) == 0 {
		log.Warn().Str("session", snap.ID).Str("turn_id", turnID).Str("code", status.Code(err).String()).Msg("coordination.commit_unconfirmed")
		return receiptRules + "Delivery unknown. Report this and do not retry."
	}
	log.Info().Str("session", snap.ID).Str("turn_id", turnID).Msg("coordination.applied")
	return receiptRules + string(resp.ReceiptJson)
}

// Resolve a distribution-owned binding only. No endpoint, API key or model
// override from user text, a pack, an arbitrary launch spec or the service
// account's environment is used. Non-portable models stay in their own Agent.
func routingModel(snap session.Snapshot) (*agentprofile.Provider, string) {
	var frozen struct {
		Profile *struct {
			Configured string                   `json:"configured_model"`
			Model      string                   `json:"model"`
			Effort     string                   `json:"reasoning_effort"`
			Provider   *pb.AgentProfileProvider `json:"provider"`
		} `json:"profile_spec"`
	}
	if json.Unmarshal([]byte(snap.LaunchSpec), &frozen) != nil || frozen.Profile == nil || frozen.Profile.Provider == nil {
		return nil, ""
	}
	f := frozen.Profile
	runtime, err := agentprofile.ResolveRuntimeOption(snap.AgentType)
	if err != nil {
		return nil, ""
	}
	model, err := agentprofile.ResolveRuntimeModel(runtime, f.Configured)
	if err != nil || model.Provider == nil || model.Kind != agentprofile.ModelKindProvider {
		return nil, ""
	}
	p := model.Provider
	if p.APIKeyLiteral == "" || p.BaseURL != f.Provider.BaseUrl || p.UpstreamModel != f.Provider.UpstreamModel || p.WireAPI != f.Provider.WireApi {
		return nil, ""
	}
	switch p.WireAPI {
	case "chat-completions", "responses-via-chat-completions":
	default:
		return nil, ""
	}
	if m := snap.EffectiveModel; m != "" && m != f.Model && m != f.Configured && m != p.UpstreamModel {
		return nil, ""
	}
	effort := f.Effort
	if effort == "" {
		effort = f.Provider.Thinking["reasoning_effort"]
	}
	if effort == "" {
		effort = p.Thinking["reasoning_effort"]
	}
	if agentprofile.ValidateRuntimeReasoningEffort(runtime, model, effort) != nil {
		return nil, ""
	}
	return p, effort
}

var coordinatorHTTP = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("redirect denied") }}

func (s *server) inferPlan(ctx context.Context, snap session.Snapshot, view []byte) ([]byte, bool) {
	p, effort := routingModel(snap)
	if p == nil || len(view) > 64<<10 {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if engine, err := adapter.Get(snap.AgentType); err == nil {
		providerID, _ := engine.Capabilities().Protocol.StructuredProvider()
		if _, base, err := s.resolveProviderEndpoint(ctx, snap.LaunchSpec, providerID, snap.ExtraArgs); err != nil {
			return nil, false
		} else if base != "" {
			p.BaseURL = base
		}
	}
	return requestPlan(ctx, coordinatorHTTP, p, effort, snap.ID, view)
}

func requestPlan(ctx context.Context, client *http.Client, p *agentprofile.Provider, effort, sid string, view []byte) ([]byte, bool) {
	data := map[string]any{"model": p.UpstreamModel, "stream": false, "max_tokens": 2048,
		"messages": []map[string]string{{"role": "system", "content": "Return only a JSON plan without prose, tools or answer. " + coordinator.Rules}, {"role": "user", "content": string(view)}}}
	if effort != "" {
		data["reasoning_effort"] = effort
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return nil, false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(p.BaseURL, "/")+"/chat/completions", bytes.NewReader(raw))
	if err != nil {
		return nil, false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+p.APIKeyLiteral)
	req.Header.Set("X-Session-Id", sid)
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		log.Warn().Bool("deadline", ctx.Err() != nil).Str("session", sid).Msg("coordination.provider_unavailable")
		return nil, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		log.Warn().Int("status", resp.StatusCode).Str("session", sid).Msg("coordination.provider_rejected")
		return nil, false
	}
	var reply struct {
		Choices []struct {
			Message struct{ Content string }
			Finish  string `json:"finish_reason"`
		}
		Usage struct {
			Prompt  int  `json:"prompt_tokens"`
			Hits    *int `json:"prompt_cache_hit_tokens"`
			Details struct {
				Cached *int `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
		}
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 256<<10)).Decode(&reply) != nil || len(reply.Choices) != 1 || reply.Choices[0].Finish != "stop" {
		return nil, false
	}
	event := log.Info().Str("session", sid).Str("model", p.UpstreamModel).Str("effort", effort).Dur("elapsed", time.Since(start)).Int("input_tokens", reply.Usage.Prompt)
	if hits := reply.Usage.Details.Cached; hits != nil {
		event.Int("cached_tokens", *hits)
	} else if reply.Usage.Hits != nil {
		event.Int("cached_tokens", *reply.Usage.Hits)
	}
	event.Msg("coordination.inference")
	return []byte(strings.TrimSpace(reply.Choices[0].Message.Content)), true
}
