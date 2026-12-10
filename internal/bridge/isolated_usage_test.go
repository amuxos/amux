package bridge

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/amuxos/amux/internal/principal"
	"github.com/amuxos/amux/internal/sessionlaunch"
	pb "github.com/amuxos/amux/internal/transport/pbgen"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func newUsageFixture(t *testing.T, b *Bridge) *sql.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "bridge.db")
	db, err := openBridgeDB(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	b.db = db
	b.usage, err = openIsolatedUsage(db.db, b.currentBridgeId())
	if err != nil {
		t.Fatal(err)
	}
	reader, err := sql.Open("sqlite", bridgeReadOnlyDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reader.Close() })
	return reader
}

func usageHuman(scope, user, message string) context.Context {
	return context.WithValue(context.Background(), usageActorKey{}, usageActor{scope: scope, openID: user, message: message})
}

func recordUsageInput(t *testing.T, b *Bridge, at time.Time, scope, user, message, session string) {
	t.Helper()
	u := b.usage
	event := usageEvent{key: u.digest("input", u.bridgeID, message), kind: "input", scope: scope, user: u.digest("user", u.bridgeID, user)}
	if err := u.stage(context.Background(), []usageEvent{event}, at); err != nil {
		t.Fatal(err)
	}
	if err := b.db.RecordTurnLinks([]TurnLink{{
		BridgeID: u.bridgeID, RootMsgID: "topic", MessageID: message, OpenID: user,
		SessionID: session, TurnID: "turn", SubmittedAt: at, usageEventKey: event.key,
		usageSessionKey: u.digest("session", session),
	}}); err != nil {
		t.Fatal(err)
	}
}

func recordUsageCreation(t *testing.T, b *Bridge, at time.Time, scope, root, id, launch string) {
	t.Helper()
	creation := b.usageCreated(usageHuman(scope, "actor", root), "actor", sessionlaunch.SessionRef{
		ID: id, LaunchID: launch, CreatedAt: at.Unix(), IsolationBackend: principal.BackendLinuxDAC,
	})
	if creation == nil {
		t.Fatal("no creation fact for verified launch")
	}
	if err := b.db.UpsertChat(LarkChat{
		BridgeId: b.currentBridgeId(), RootMsgID: root, ChatID: "chat",
		TargetID: "target", SessionName: root, usageCreation: creation,
	}); err != nil {
		t.Fatal(err)
	}
}

func usageReportsFor(t *testing.T, u *isolatedUsage, scope string, at time.Time) []usageWeek {
	t.Helper()
	reports, err := u.reports(context.Background(), scope, usageWeekStart(at))
	if err != nil {
		t.Fatal(err)
	}
	return reports
}

func TestIsolatedUsageWeeklySnapshots(t *testing.T) {
	ctx := context.Background()
	b := &Bridge{bridgeID: "feishu:test"}
	reader := newUsageFixture(t, b)
	// This is Monday 00:00 in Shanghai and still Sunday in UTC.
	monday := time.Date(2026, 12, 6, 16, 0, 0, 0, time.UTC).In(usageLocation)
	now := monday.AddDate(0, 0, 9)
	if _, err := b.db.db.Exec(`INSERT INTO feishu_usage_coverage VALUES (?,?,?)`,
		b.currentBridgeId(), monday.AddDate(0, 0, -7).Unix(), now.Unix()); err != nil {
		t.Fatal(err)
	}
	recordUsageCreation(t, b, monday, usageGroup, "root1", "s1", "launch1")
	recordUsageCreation(t, b, monday, usageGroup, "rebound", "s1", "different-launch")
	recordUsageCreation(t, b, monday, usageGroup, "root3", "s3", "launch3")
	recordUsageCreation(t, b, monday.Add(-time.Second), usagePrivate, "root2", "s2", "launch2")

	recordUsageInput(t, b, monday.Add(-time.Second), usageGroup, "u2", "before", "s1")
	recordUsageInput(t, b, monday, usageGroup, "u1", "m1", "s1")
	recordUsageInput(t, b, monday.Add(time.Hour), usageGroup, "u1", "m2", "s1")
	recordUsageInput(t, b, monday.AddDate(0, 0, 1), usageGroup, "u2", "m3", "s1")
	recordUsageInput(t, b, monday.AddDate(0, 0, 1), usagePrivate, "u1", "m4", "s2")
	// A replay writes a newer turn-link timestamp without changing attribution.
	recordUsageInput(t, b, monday.AddDate(0, 0, 7), usageGroup, "u1", "m1", "s1")
	recordUsageInput(t, b, monday.AddDate(0, 0, 7), usageGroup, "u2", "after", "s1")
	if _, err := b.db.db.Exec(`DELETE FROM lark_chats`); err != nil {
		t.Fatal(err)
	}
	if err := b.usage.rebuild(ctx, reader, now); err != nil {
		t.Fatal(err)
	}

	all := usageReportsFor(t, b.usage, usageAll, now)
	week := all[1]
	if week.Start != "2026-12-07" || week.State != "settled" || week.NewSessions != 2 ||
		week.ActiveUsers != 2 || week.ActiveSessions != 2 || week.Inputs != 4 || week.Participants != [3]int{0, 1, 0} {
		t.Fatalf("unexpected aggregate: %+v", week)
	}
	if *week.DailyActive[0] != 1 || *week.DailyActive[1] != 2 || *week.DailyActive[2] != 0 || all[0].DailyActive[3] != nil {
		t.Fatalf("unexpected daily coverage: %+v", week.DailyActive)
	}
	if all[0].Inputs != 1 || all[1].Inputs != 4 || all[2].Inputs != 1 || all[2].NewSessions != 1 || all[3].State != "no_data" {
		t.Fatalf("boundary or retention mismatch: %+v", all[:4])
	}
	group := usageReportsFor(t, b.usage, usageGroup, now)[1]
	dm := usageReportsFor(t, b.usage, usagePrivate, now)[1]
	if group.Inputs != 3 || group.ActiveUsers != 2 || dm.ActiveUsers != 1 || dm.NewSessions != 0 || dm.Participants != [3]int{} {
		t.Fatalf("unexpected entry-point splits: group %+v, DM %+v", group, dm)
	}
	// Reopen the collector with the same DB and expire facts before querying.
	reopened, err := openIsolatedUsage(b.db.db, b.currentBridgeId())
	if err != nil {
		t.Fatal(err)
	}
	later := now.AddDate(0, 0, 42)
	if err := reopened.rebuild(ctx, reader, later); err != nil {
		t.Fatal(err)
	}
	if saved := usageReportsFor(t, reopened, usageAll, later)[7]; saved.Start != week.Start || saved.Inputs != 4 {
		t.Fatalf("archived report changed after fact retention: %+v", saved)
	}
}

func TestIsolatedUsageSubmitReceiptsAndGaps(t *testing.T) {
	b, hub := newBridgeForInputTest(t)
	reader := newUsageFixture(t, b)
	now := time.Now()
	from := usageWeekStart(now)
	if _, err := b.db.db.Exec(`INSERT INTO feishu_usage_coverage VALUES (?,?,?)`, b.currentBridgeId(), from.Unix(), now.Unix()); err != nil {
		t.Fatal(err)
	}
	hub.targets = []*pb.Target{{Id: "target", Sessions: []*pb.Session{{
		Id: "session-test", Name: "s1", WorkspaceSource: "feishu",
		ExecutionIdentity: &pb.ExecutionIdentity{
			IsolationBackend: principal.BackendLinuxDAC, Source: string(principal.SourceFeishu), OriginActorPrincipalId: "owner-principal",
		},
	}}}}
	chat := &LarkChat{BridgeId: b.currentBridgeId(), RootMsgID: "topic", TargetID: "target", SessionName: "s1"}
	if err := b.db.UpsertChat(*chat); err != nil {
		t.Fatal(err)
	}
	first := usageInputRefs(usageHuman(usageGroup, "actor-a", "first"), "actor-a", "first")
	second := usageInputRefs(usageHuman(usageGroup, "actor-b", "second"), "actor-b", "second")
	automated := usageInputRefs(context.Background(), "actor-a", "automated")
	ctx := context.Background()
	if _, err := b.submitToSessionForMessages(ctx, chat, "merged", append(append(first, second...), automated...)); err != nil {
		t.Fatal(err)
	}
	hub.routeErrs = map[string]error{"Submit": status.Error(codes.PermissionDenied, "blocked")}
	rejected := usageInputRefs(usageHuman(usageGroup, "actor-c", "rejected"), "actor-c", "rejected")
	if _, err := b.submitToSessionForMessages(ctx, chat, "blocked", rejected); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("expected rejected submit, got %v", err)
	}
	hub.routeErrs["Submit"] = context.DeadlineExceeded
	unknown := usageInputRefs(usageHuman(usageGroup, "actor-d", "unknown"), "actor-d", "unknown")
	if _, err := b.submitToSessionForMessages(ctx, chat, "lost receipt", unknown); err == nil {
		t.Fatal("expected lost receipt")
	}
	// Age the unknown attempt into the visible coverage gap window.
	if _, err := b.db.db.Exec(`UPDATE feishu_usage_events SET started_at=? WHERE event_key=?`, from.Unix(),
		b.usage.digest("input", b.currentBridgeId(), "unknown")); err != nil {
		t.Fatal(err)
	}
	now = time.Now().Add(2 * time.Minute)
	if err := b.usage.rebuild(ctx, reader, now); err != nil {
		t.Fatal(err)
	}
	week := usageReportsFor(t, b.usage, usageAll, now)[0]
	if week.State != "partial" || week.Inputs != 2 || week.ActiveUsers != 2 || week.ActiveSessions != 1 || week.Participants != [3]int{0, 1, 0} {
		t.Fatalf("unexpected submit report: %+v", week)
	}
	var pending int
	if err := b.db.db.QueryRow(`SELECT COUNT(*) FROM feishu_usage_events WHERE occurred_at=0`).Scan(&pending); err != nil || pending != 1 {
		t.Fatalf("pending submissions = %d, err = %v, want only the unknown receipt", pending, err)
	}
}

func TestIsolatedUsageRequiresCurrentBotOwner(t *testing.T) {
	b, _ := newBridgeForInputTest(t)
	newUsageFixture(t, b)
	b.secrets = &Secrets{OpenId: "owner"}
	ctx := context.Background()
	in := ConsoleWorkspaceRequest{Profile: b.ProfileName(), Browser: strings.Repeat("a", 64), Expires: time.Now().Add(time.Minute).Unix()}
	get := func() error {
		_, err := b.ConsoleWorkspace(ctx, "usage", in)
		return err
	}
	denied := func() {
		t.Helper()
		if err := get(); status.Code(err) != codes.PermissionDenied {
			t.Fatalf("wanted owner denial, got %v", err)
		}
	}
	denied()
	b.rememberPrivateManagementCard("member", "card-member")
	b.browserCards.sessions = map[string]*browserWorkspace{in.Browser: {
		openID: "member", messageID: "card-member", expiry: time.Now().Add(time.Minute),
	}}
	denied()
	b.rememberPrivateManagementCard("owner", "card-owner")
	b.browserCards.sessions[in.Browser] = &browserWorkspace{
		owner: true, openID: "owner", messageID: "card-owner", expiry: time.Now().Add(time.Minute),
	}
	report, err := b.ConsoleWorkspace(ctx, "usage", in)
	if err != nil || report.Usage == nil || len(report.Usage.Weeks) != usageReportWeeks {
		t.Fatalf("valid private binding report = %+v, %v", report, err)
	}
	in.Profile = "another-bot"
	denied()
	in.Profile = b.ProfileName()
	b.secrets.OpenId = "new-owner"
	denied()
	b.secrets.OpenId = "owner"
	denied() // The owner change invalidated the binding.
}
