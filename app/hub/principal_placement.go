package hub

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"slices"

	"github.com/amuxos/amux/internal/principal"
	"github.com/amuxos/amux/internal/registry"
	pb "github.com/amuxos/amux/internal/transport/pbgen"
)

// principalSessionTarget uses current capabilities for new placements and
// persists the winner before any worker can provision an account or workspace.
func principalSessionTarget(store *principal.Store, id, requested, agent string, explicit bool, targets []*pb.Target) (string, error) {
	p, err := store.Get(id)
	if err != nil {
		return "", err
	}
	home, err := existingPrincipalTarget(p, targets)
	if err != nil {
		return "", err
	}
	if home != "" && !explicit {
		requested = ""
	}
	var candidate string
	var best [32]byte
	for _, t := range targets {
		caps := t.GetCapabilities()
		if t.GetId() == "" || t.Status != string(registry.StatusOnline) || caps.GetIsolationHelperProtocol() == "" || caps.GetIsolationDegradedReason() != "" || !slices.Contains(caps.GetIsolation(), principal.BackendLinuxDAC) || !slices.Contains(caps.GetAgentTypes(), agent) {
			continue
		}
		if home != "" && home != t.Id || requested != "" && requested != t.Id {
			continue
		}
		// Rendezvous hashing spreads fresh users without dependence on map order.
		score := sha256.Sum256([]byte(id + "\x00" + t.Id))
		if candidate == "" || bytes.Compare(score[:], best[:]) > 0 {
			candidate, best = t.Id, score
		}
	}
	if requested != "" && home != "" && requested != home {
		return "", fmt.Errorf("principal environment is fixed to target %s", home)
	}
	if candidate == "" {
		return "", fmt.Errorf("%w: principal environment target %q", registry.ErrNoMatchingRuntime, home)
	}
	if p.EnvironmentTargetID != "" {
		return candidate, nil
	}
	winner, err := store.ClaimEnvironmentTarget(id, candidate)
	if err != nil {
		return "", err
	}
	if winner != candidate {
		// Recheck availability, capability and an explicit target against the winner.
		return principalSessionTarget(store, id, requested, agent, explicit, targets)
	}
	return winner, nil
}

func existingPrincipalTarget(p principal.Principal, targets []*pb.Target) (string, error) {
	home := p.EnvironmentTargetID
	if home == "" {
		// Upgrade existing installations using positive evidence of the user's DAC
		// environment. Never choose arbitrarily between two existing environments.
		for _, t := range targets {
			for _, sess := range t.GetSessions() {
				identity := sess.GetExecutionIdentity()
				if identity.GetEffectivePrincipalId() != p.ID || identity.GetIsolationBackend() != principal.BackendLinuxDAC {
					continue
				}
				if home != "" && home != t.Id {
					return "", fmt.Errorf("%w: multiple existing environment targets", principal.ErrIdentityMismatch)
				}
				home = t.Id
			}
		}
	}

	if home == "" && p.PreviousEnvironmentPossible {
		return "", fmt.Errorf("%w: cannot locate previous principal environment; reconnect its runtime", registry.ErrNoMatchingRuntime)
	}
	return home, nil
}
