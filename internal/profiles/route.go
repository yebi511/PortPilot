package profiles

import (
	"context"
	"fmt"

	"github.com/yebi511/PortPilot/internal/storage"
)

// ResolveRoute returns the ordered SSH hops followed by the destination. A
// jump host's own prerequisites are included when required. A prerequisite
// already at the end of the accumulated route is reused without revisiting it.
func ResolveRoute(profiles []storage.ServerProfile, destinationID string) ([]storage.ServerProfile, error) {
	return resolveRoute(profileIndex(profiles), destinationID, make(map[string]bool))
}

func (s *Service) ResolveRoute(ctx context.Context, destinationID string) ([]storage.ServerProfile, error) {
	profiles, err := s.store.Profiles(ctx)
	if err != nil {
		return nil, err
	}
	return ResolveRoute(profiles, destinationID)
}

func profileIndex(profiles []storage.ServerProfile) map[string]storage.ServerProfile {
	index := make(map[string]storage.ServerProfile, len(profiles))
	for _, profile := range profiles {
		index[profile.ID] = profile
	}
	return index
}

func validateProfileRoutes(profiles []storage.ServerProfile, candidate storage.ServerProfile) error {
	index := profileIndex(profiles)
	index[candidate.ID] = candidate

	// An edit to a jump host also changes routes that depend on it. Validate
	// the candidate and the reverse dependency closure before saving.
	reverse := make(map[string][]string)
	for _, profile := range index {
		for _, jumpID := range profile.JumpHostIDs {
			reverse[jumpID] = append(reverse[jumpID], profile.ID)
		}
	}
	queue := []string{candidate.ID}
	visited := make(map[string]bool)
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if visited[id] {
			continue
		}
		visited[id] = true
		if _, err := resolveRoute(index, id, make(map[string]bool)); err != nil {
			return fmt.Errorf("invalid route for %s: %w", index[id].Name, err)
		}
		queue = append(queue, reverse[id]...)
	}
	return nil
}

func resolveRoute(index map[string]storage.ServerProfile, id string, visiting map[string]bool) ([]storage.ServerProfile, error) {
	profile, exists := index[id]
	if !exists {
		return nil, fmt.Errorf("missing server profile %q", id)
	}
	if visiting[id] {
		return nil, fmt.Errorf("cyclic SSH route at %q", profile.Name)
	}
	visiting[id] = true
	defer delete(visiting, id)

	route := make([]storage.ServerProfile, 0, len(profile.JumpHostIDs)+1)
	explicit := make(map[string]bool, len(profile.JumpHostIDs))
	for _, jumpID := range profile.JumpHostIDs {
		if explicit[jumpID] {
			return nil, fmt.Errorf("repeated jump host %q", jumpID)
		}
		explicit[jumpID] = true
		prerequisites, err := resolveRoute(index, jumpID, visiting)
		if err != nil {
			return nil, err
		}
		overlap := sharedSuffixPrefix(route, prerequisites)
		if overlap == len(prerequisites) {
			return nil, fmt.Errorf("repeated jump host %q", prerequisites[len(prerequisites)-1].Name)
		}
		for _, hop := range prerequisites[overlap:] {
			if containsProfile(route, hop.ID) {
				return nil, fmt.Errorf("SSH route would revisit %q", hop.Name)
			}
			route = append(route, hop)
		}
	}
	if containsProfile(route, profile.ID) {
		return nil, fmt.Errorf("SSH route would revisit destination %q", profile.Name)
	}
	return append(route, profile), nil
}

func sharedSuffixPrefix(route, next []storage.ServerProfile) int {
	for length := min(len(route), len(next)); length > 0; length-- {
		matched := true
		for i := 0; i < length; i++ {
			if route[len(route)-length+i].ID != next[i].ID {
				matched = false
				break
			}
		}
		if matched {
			return length
		}
	}
	return 0
}

func containsProfile(route []storage.ServerProfile, id string) bool {
	for _, profile := range route {
		if profile.ID == id {
			return true
		}
	}
	return false
}
