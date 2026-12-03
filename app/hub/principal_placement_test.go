package hub

import (
	"errors"
	"path/filepath"
	"sync"
	"testing"

	"github.com/amuxos/amux/internal/principal"
	"github.com/amuxos/amux/internal/registry"
	pb "github.com/amuxos/amux/internal/transport/pbgen"
)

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
			_, _ = principalSessionTarget(store, p.ID, target.Id, "pi", true, []*pb.Target{a, b})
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
	if got, err := principalSessionTarget(store, p.ID, other.Id, "pi", false, []*pb.Target{ready("new"), other, home}); err != nil || got != home.Id {
		t.Fatalf("soft default: %q %v", got, err)
	}
	if _, err := principalSessionTarget(store, p.ID, other.Id, "pi", true, []*pb.Target{home, other}); err == nil {
		t.Fatal("explicit conflict accepted")
	}
	if _, err := principalSessionTarget(store, p.ID, "", "pi", false, []*pb.Target{other}); !errors.Is(err, registry.ErrNoMatchingRuntime) {
		t.Fatalf("offline home: %v", err)
	}
	home.Capabilities.IsolationDegradedReason = "helper unavailable"
	if _, err := principalSessionTarget(store, p.ID, "", "pi", false, []*pb.Target{home, other}); !errors.Is(err, registry.ErrNoMatchingRuntime) {
		t.Fatalf("degraded home: %v", err)
	}
}

func TestPrincipalPlacementReadsLegacySessionOwner(t *testing.T) {
	p := principal.Principal{ID: "owner"}
	p.PreviousEnvironmentPossible = true
	if _, err := existingPrincipalTarget(p, nil); !errors.Is(err, registry.ErrNoMatchingRuntime) {
		t.Fatalf("offline legacy environment: %v", err)
	}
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
