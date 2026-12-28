package profiles

import (
	"context"
	"reflect"
	"testing"

	"github.com/yebi511/PortPilot/internal/storage"
)

func routeProfile(id string, jumps ...string) storage.ServerProfile {
	return storage.ServerProfile{ID: id, Name: id, JumpHostIDs: jumps}
}

func routeIDs(route []storage.ServerProfile) []string {
	ids := make([]string, 0, len(route))
	for _, profile := range route {
		ids = append(ids, profile.ID)
	}
	return ids
}

func TestResolveOrderedRoutes(t *testing.T) {
	for _, test := range []struct {
		name     string
		profiles []storage.ServerProfile
		want     []string
	}{
		{"direct", []storage.ServerProfile{routeProfile("target")}, []string{"target"}},
		{"single", []storage.ServerProfile{routeProfile("a"), routeProfile("target", "a")}, []string{"a", "target"}},
		{"multi", []storage.ServerProfile{routeProfile("a"), routeProfile("b"), routeProfile("target", "b", "a")}, []string{"b", "a", "target"}},
		{"nested", []storage.ServerProfile{routeProfile("a"), routeProfile("b", "a"), routeProfile("target", "b")}, []string{"a", "b", "target"}},
		{"shared prerequisite", []storage.ServerProfile{routeProfile("a"), routeProfile("b", "a"), routeProfile("target", "a", "b")}, []string{"a", "b", "target"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			route, err := ResolveRoute(test.profiles, "target")
			if err != nil || !reflect.DeepEqual(routeIDs(route), test.want) {
				t.Fatalf("resolved %v, %v; want %v", routeIDs(route), err, test.want)
			}
		})
	}
}

func TestRejectInvalidRoutes(t *testing.T) {
	for _, test := range []struct {
		name     string
		profiles []storage.ServerProfile
	}{
		{"missing", []storage.ServerProfile{routeProfile("target", "missing")}},
		{"self", []storage.ServerProfile{routeProfile("target", "target")}},
		{"cycle", []storage.ServerProfile{routeProfile("a", "target"), routeProfile("target", "a")}},
		{"duplicate", []storage.ServerProfile{routeProfile("a"), routeProfile("target", "a", "a")}},
		{"revisit", []storage.ServerProfile{routeProfile("a"), routeProfile("b", "a"), routeProfile("target", "b", "a")}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := ResolveRoute(test.profiles, "target"); err == nil {
				t.Fatal("invalid route accepted")
			}
		})
	}
}

func TestSaveRejectsCycleWithoutChangingExistingRoutes(t *testing.T) {
	ctx := context.Background()
	service, _, _, _ := newTestService(t)
	a, err := service.Save(ctx, profileRequest("a"))
	if err != nil {
		t.Fatal(err)
	}
	request := profileRequest("b")
	request.Profile.JumpHostIDs = []string{a.Profile.ID}
	b, err := service.Save(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	changed := a.Profile
	changed.JumpHostIDs = []string{b.Profile.ID}
	if _, err := service.Save(ctx, SaveRequest{Profile: changed}); err == nil {
		t.Fatal("cyclic route was saved")
	}
	resolved, err := service.ResolveRoute(ctx, b.Profile.ID)
	if err != nil || !reflect.DeepEqual(routeIDs(resolved), []string{a.Profile.ID, b.Profile.ID}) {
		t.Fatalf("original route changed: %v, %v", routeIDs(resolved), err)
	}
}
