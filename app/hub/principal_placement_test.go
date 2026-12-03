package hub

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	"github.com/amuxos/amux/internal/principal"
	"github.com/amuxos/amux/internal/registry"
	"github.com/amuxos/amux/internal/task"
	pb "github.com/amuxos/amux/internal/transport/pbgen"
)

func placementFleet(targets ...*pb.Target) func(context.Context, string) ([]*pb.Target, error) {
	return (&fakeRouterHub{targets: targets}).ListPlacementTargets
}

func TestPrincipalPlacementPersistsAndIgnoresMembershipChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "principals.db")
	store, err := principal.OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	p, err := store.Create(principal.Principal{Kind: principal.KindHuman, DisplayName: "human"})
	if err != nil {
		t.Fatal(err)
	}
	ready := func(id string) *pb.Target {
		return &pb.Target{Id: id, Status: "online", Capabilities: &pb.TargetCapabilities{Isolation: []string{"linux-dac"}, IsolationHelperProtocol: "1", AgentTypes: []string{"pi"}}}
	}
	a, b := ready("a"), ready("b")
	var wg sync.WaitGroup
	for _, target := range []*pb.Target{a, b, a, b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = principalSessionTarget(t.Context(), store, p.ID, target.Id, "pi", true, placementFleet(a, b))
		}()
	}
	wg.Wait()
	winner, err := store.Get(p.ID)
	if err != nil || winner.EnvironmentTargetID != "a" && winner.EnvironmentTargetID != "b" {
		t.Fatalf("claim: %+v, %v", winner, err)
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = principal.OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	home, other := a, b
	if home.Id != winner.EnvironmentTargetID {
		home, other = other, home
	}
	if got, err := principalSessionTarget(t.Context(), store, p.ID, other.Id, "pi", false, placementFleet(ready("new"), other, home)); err != nil || got != home.Id {
		t.Fatalf("soft default: %q %v", got, err)
	}
	if _, err := principalSessionTarget(t.Context(), store, p.ID, other.Id, "pi", true, placementFleet(home, other)); err == nil {
		t.Fatal("explicit conflict accepted")
	}
	if _, err := principalSessionTarget(t.Context(), store, p.ID, "", "pi", false, placementFleet(other)); !errors.Is(err, registry.ErrNoMatchingRuntime) {
		t.Fatalf("offline home: %v", err)
	}
	home.Capabilities.IsolationDegradedReason = "helper unavailable"
	if _, err := principalSessionTarget(t.Context(), store, p.ID, "", "pi", false, placementFleet(home, other)); !errors.Is(err, registry.ErrNoMatchingRuntime) {
		t.Fatalf("degraded home: %v", err)
	}
}

func TestPrincipalPlacementReadsLegacySessionOwner(t *testing.T) {
	p := principal.Principal{ID: "owner"}
	legacy := &pb.Session{ExecutionIdentity: &pb.ExecutionIdentity{EffectivePrincipalId: p.ID, IsolationBackend: "linux-dac"}}
	a, b := &pb.Target{Id: "a", Sessions: []*pb.Session{legacy}}, &pb.Target{Id: "b"}
	if got, err := existingPrincipalTarget(p, []*pb.Target{a, b}); got != "a" || err != nil {
		t.Fatalf("legacy home: %s %v", got, err)
	}
	b.Sessions = []*pb.Session{legacy}
	if _, err := existingPrincipalTarget(p, []*pb.Target{a, b}); !errors.Is(err, principal.ErrIdentityMismatch) {
		t.Fatalf("split home: %v", err)
	}
}

func TestPassthroughHistoryAfterUpgradeGetsFirstIsolatedPlacement(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		name := "automatic"
		if explicit {
			name = "explicit"
		}
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "principals.db")
			store, err := principal.OpenStore(path)
			if err != nil {
				t.Fatal(err)
			}
			p, err := store.Create(principal.Principal{Kind: principal.KindHuman, DisplayName: "existing"})
			if err != nil {
				t.Fatal(err)
			}
			identity, err := store.FreezeExecution(principal.ActorContext{ActorPrincipalID: p.ID, Source: principal.SourceCLI}, "", "", "session:passthrough", nil)
			if err != nil || identity.CreationAuthorizationDecisionID == "" {
				t.Fatalf("passthrough identity: %+v, %v", identity, err)
			}
			if err = store.Close(); err != nil {
				t.Fatal(err)
			}
			// Reproduce the derived table already present in an upgraded installation.
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			_, err = db.Exec("CREATE TABLE IF NOT EXISTS legacy_environment_owners (principal_id TEXT PRIMARY KEY)")
			if err == nil {
				_, err = db.Exec("INSERT INTO legacy_environment_owners SELECT effective_principal_id FROM authorization_decisions WHERE allowed=1")
			}
			if err != nil {
				t.Fatal(err)
			}
			if err = db.Close(); err != nil {
				t.Fatal(err)
			}
			store, err = principal.OpenStore(path)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			worker := &pb.Target{Id: "available", Status: "online", Capabilities: &pb.TargetCapabilities{Isolation: []string{"linux-dac"}, IsolationHelperProtocol: "1", AgentTypes: []string{"pi"}}}
			router := &taskRouter{principals: store, hub: &fakeRouterHub{targets: []*pb.Target{worker}}, placementRequiresIsolation: true}
			req, err := router.scheduleRequestFromSpec(t.Context(), task.Spec{Agent: "pi", ExecutionIdentity: &identity})
			if err != nil || !req.RequirePrincipalIsolation || req.RequiredTargetID != "" {
				t.Fatalf("first isolated task scheduling: %+v, %v", req, err)
			}
			requested := ""
			if explicit {
				requested = worker.Id
			}
			got, err := principalSessionTarget(t.Context(), store, p.ID, requested, "pi", explicit, placementFleet(worker))
			if err != nil || got != worker.Id {
				t.Fatalf("first isolated placement = %q, %v", got, err)
			}
			saved, err := store.Get(p.ID)
			if err != nil || saved.EnvironmentTargetID != got {
				t.Fatalf("stored home: %+v, %v", saved, err)
			}
		})
	}
}
