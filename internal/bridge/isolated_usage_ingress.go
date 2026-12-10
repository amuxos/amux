package bridge

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/amuxos/amux/internal/principal"
	"github.com/amuxos/amux/internal/sessionlaunch"
	pb "github.com/amuxos/amux/internal/transport/pbgen"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type usageActorKey struct{}

type usageActor struct {
	message, openID, scope string
}

func usageInputRefs(ctx context.Context, openID, messageID string) []turnInputRef {
	inputs := compactTurnInputRefs(openID, messageID)
	actor, ok := ctx.Value(usageActorKey{}).(usageActor)
	if len(inputs) == 1 && ok && actor.openID == openID && actor.message == messageID {
		inputs[0].usageScope = actor.scope
	}
	return inputs
}

func (b *Bridge) stageUsageLaunch(ctx context.Context, author, launchID string) []usageEvent {
	actor, ok := ctx.Value(usageActorKey{}).(usageActor)
	if b.usage == nil || !ok || actor.openID != author || launchID == "" {
		return nil
	}
	return b.stageUsage(ctx, []usageEvent{{
		key: b.usage.digest("creation", launchID), kind: "creation", scope: actor.scope,
	}})
}

type usageCreation struct {
	store                       *isolatedUsage
	eventKey, sessionKey, scope string
	createdAt                   int64
}

func (b *Bridge) usageCreated(ctx context.Context, author string, ref sessionlaunch.SessionRef) *usageCreation {
	actor, ok := ctx.Value(usageActorKey{}).(usageActor)
	if b.usage == nil || !ok || actor.openID != author || ref.IsolationBackend != principal.BackendLinuxDAC ||
		ref.ID == "" || ref.LaunchID == "" || ref.CreatedAt <= 0 {
		return nil
	}
	return &usageCreation{
		store: b.usage, eventKey: b.usage.digest("creation", ref.LaunchID), sessionKey: b.usage.digest("session", ref.ID),
		scope: actor.scope, createdAt: ref.CreatedAt,
	}
}

func (c *usageCreation) record(tx *sql.Tx) {
	now := time.Now()
	// The creation fact and its authoritative binding commit together.
	_, err := tx.Exec(`INSERT INTO feishu_usage_events
		(event_key,bridge_id,scope,kind,started_at,occurred_at,session_key,user_key)
		SELECT ?,?,?,'creation',?,?,?,''
		WHERE NOT EXISTS(SELECT 1 FROM feishu_usage_events WHERE kind='creation' AND session_key=? AND occurred_at>0)
		ON CONFLICT(event_key) DO UPDATE SET occurred_at=excluded.occurred_at,session_key=excluded.session_key WHERE occurred_at=0`,
		c.eventKey, c.store.bridgeID, c.scope, now.Unix(), c.createdAt, c.sessionKey, c.sessionKey)
	if err != nil {
		c.store.noteError(now, err)
		return
	}
	// Recovered launches can refer to a Session whose first creation was
	// already recorded. Remove only this launch's redundant pending fact.
	_, err = tx.Exec(`DELETE FROM feishu_usage_events WHERE event_key=? AND occurred_at=0`, c.eventKey)
	c.store.noteError(now, err)
}

func (b *Bridge) stageUsage(ctx context.Context, events []usageEvent) []usageEvent {
	if len(events) == 0 {
		return nil
	}
	now := time.Now()
	usageCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	if err := b.usage.stage(usageCtx, events, now); err != nil {
		b.usage.noteError(now, err)
		for i := range events {
			events[i].new = false
		}
	}
	return events
}

func (b *Bridge) discardRejectedUsage(ctx context.Context, events []usageEvent, err error) {
	if len(events) == 0 {
		return
	}
	switch status.Code(err) {
	case codes.NotFound, codes.InvalidArgument, codes.PermissionDenied, codes.Unauthenticated, codes.AlreadyExists, codes.FailedPrecondition, codes.ResourceExhausted:
	default:
		var startErr *sessionlaunch.StartError
		if !errors.As(err, &startErr) || startErr.Kind != sessionlaunch.ErrorInvalidRequest {
			return
		}
	}
	usageCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 250*time.Millisecond)
	defer cancel()
	b.usage.noteError(time.Now(), b.usage.discard(usageCtx, events))
}

func (b *Bridge) stageUsageInputs(ctx context.Context, chat *LarkChat, inputs []turnInputRef) []usageEvent {
	if b.usage == nil || chat.BridgeId != b.usage.bridgeID {
		return nil
	}
	events := make([]usageEvent, 0, len(inputs))
	for _, input := range inputs {
		if input.usageScope != "" {
			events = append(events, usageEvent{
				key: b.usage.digest("input", chat.BridgeId, input.MessageID), kind: "input", scope: input.usageScope,
				user: b.usage.digest("user", chat.BridgeId, input.OpenID),
			})
		}
	}
	if len(events) == 0 {
		return nil
	}
	queryCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	source, err := b.db.findChatEntrySource(queryCtx, chat.BridgeId, chat.RootMsgID)
	if err != nil {
		b.usage.noteError(time.Now(), err)
		return nil
	}
	if source == ChatEntrySourceGroupWatch {
		return nil
	}
	return b.stageUsage(ctx, events)
}

// A missing identity is unknown, especially during a rolling upgrade. A
// known other source, child, shared execution, or backend is out of scope.
func usageSessionExcluded(s *pb.Session) bool {
	identity := s.GetExecutionIdentity()
	backend, source := identity.GetIsolationBackend(), s.GetWorkspaceSource()
	return (backend != "" && backend != principal.BackendLinuxDAC) ||
		(source != "" && source != "feishu") || s.GetOwnerTaskId() != "" || s.GetAgentInstanceId() != "" ||
		identity.GetRequestedRunAs() != "" || identity.GetParentExecutionId() != ""
}

func (b *Bridge) acceptedUsageInputs(ctx context.Context, chat *LarkChat, events []usageEvent, id string) map[string]bool {
	if len(events) == 0 || id == "" {
		return nil
	}
	sessionKey := b.usage.digest("session", id)
	queryCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 500*time.Millisecond)
	defer cancel()
	var known bool
	err := b.usage.db.QueryRowContext(queryCtx, `SELECT EXISTS(SELECT 1 FROM feishu_usage_events
		WHERE kind='creation' AND session_key=? AND occurred_at>0)`, sessionKey).Scan(&known)
	if err != nil {
		b.usage.noteError(time.Now(), err)
		return nil
	}
	if !known {
		session := b.boundSession(chat.TargetID, chat.SessionName)
		if session.GetId() != id {
			routed, err := b.hub.Route(queryCtx, chat.TargetID, "List", &pb.ListRequest{})
			if err == nil && routed != nil {
				var list pb.ListResponse
				if json.Unmarshal(routed.Payload, &list) == nil {
					for _, item := range list.GetSessions() {
						if item.GetId() == id {
							session = item
							break
						}
					}
				}
			}
		}
		if session.GetId() != id {
			return nil
		}
		if usageSessionExcluded(session) {
			b.usage.noteError(time.Now(), b.usage.discard(queryCtx, events))
			return nil
		}
		source, err := b.db.findChatEntrySource(queryCtx, chat.BridgeId, chat.RootMsgID)
		if err != nil {
			b.usage.noteError(time.Now(), err)
			return nil
		}
		identity := session.GetExecutionIdentity()
		if source != ChatEntrySourceManual || session.GetWorkspaceSource() != "feishu" ||
			identity.GetIsolationBackend() != principal.BackendLinuxDAC ||
			identity.GetSource() != string(principal.SourceFeishu) || identity.GetOriginActorPrincipalId() == "" {
			return nil
		}
	}
	accepted := make(map[string]bool, len(events))
	for _, event := range events {
		accepted[event.key] = true
	}
	return accepted
}
