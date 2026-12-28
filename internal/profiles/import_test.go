package profiles

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func previewConfig(t *testing.T, service *Service, config string) ImportPreview {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ssh_config")
	if err := os.WriteFile(path, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	preview, err := service.PreviewImport(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	return preview
}

func selection(candidate ImportCandidate, action, existingID string) ImportSelection {
	return ImportSelection{
		Key: candidate.Key, Action: action, ExistingID: existingID,
		Profile: candidate.Profile, Jumps: candidate.Jumps,
	}
}

func TestImportUpdatesAndResolvesJumpAliasesAtomically(t *testing.T) {
	ctx := context.Background()
	service, _, _, _ := newTestService(t)
	saved, err := service.Save(ctx, profileRequest("gateway"))
	if err != nil {
		t.Fatal(err)
	}
	preview := previewConfig(t, service, `Host target
HostName 10.0.0.10
ProxyJump gateway,relay
Host gateway
HostName public.example.test
User deploy
Host relay
HostName relay.internal
Host *
User default-user
`)
	if len(preview.Candidates) != 3 || len(preview.Candidates[1].Conflicts) != 1 {
		t.Fatalf("conflict preview: %+v", preview)
	}
	result, err := service.ApplyImport(ctx, []ImportSelection{
		selection(preview.Candidates[0], "import", ""),
		selection(preview.Candidates[1], "update", saved.Profile.ID),
		selection(preview.Candidates[2], "import", ""),
	})
	if err != nil || len(result.Profiles) != 3 || result.Profiles[1].ID != saved.Profile.ID {
		t.Fatalf("import: %+v, %v", result, err)
	}
	resolved, err := service.ResolveRoute(ctx, result.Profiles[0].ID)
	if err != nil || len(resolved) != 3 || resolved[0].Host != "public.example.test" || resolved[1].Host != "relay.internal" || resolved[2].Host != "10.0.0.10" {
		t.Fatalf("imported route: %+v, %v", resolved, err)
	}
}

func TestImportConflictSeparateAndSkip(t *testing.T) {
	ctx := context.Background()
	service, _, _, _ := newTestService(t)
	old, err := service.Save(ctx, profileRequest("gateway"))
	if err != nil {
		t.Fatal(err)
	}
	preview := previewConfig(t, service, "Host gateway\nHostName new.example.test\nHost target\nProxyJump gateway\n")
	if _, err := service.ApplyImport(ctx, []ImportSelection{selection(preview.Candidates[0], "import", "")}); err == nil {
		t.Fatal("conflicting name was imported without a decision")
	}
	result, err := service.ApplyImport(ctx, []ImportSelection{
		selection(preview.Candidates[0], "skip", old.Profile.ID),
		selection(preview.Candidates[1], "import", ""),
	})
	if err != nil || len(result.Profiles) != 1 || result.Profiles[0].JumpHostIDs[0] != old.Profile.ID {
		t.Fatalf("import with existing jump: %+v, %v", result, err)
	}
	result, err = service.ApplyImport(ctx, []ImportSelection{selection(preview.Candidates[0], "separate", "")})
	if err != nil || len(result.Profiles) != 1 || result.Profiles[0].Name == "gateway" || result.Profiles[0].ID == old.Profile.ID {
		t.Fatalf("import separate server: %+v, %v", result, err)
	}
}

func TestImportUnresolvedJumpDoesNotCommitPartialProfiles(t *testing.T) {
	ctx := context.Background()
	service, _, _, _ := newTestService(t)
	preview := previewConfig(t, service, "Host valid\nHostName valid.example.test\nHost target\nProxyJump missing-alias\n")
	if len(preview.Candidates) != 2 || !strings.Contains(strings.Join(preview.Candidates[1].Warnings, " "), "Unresolved jump host") {
		t.Fatalf("unresolved reference not shown: %+v", preview)
	}
	if _, err := service.ApplyImport(ctx, []ImportSelection{
		selection(preview.Candidates[0], "import", ""),
		selection(preview.Candidates[1], "import", ""),
	}); err == nil {
		t.Fatal("unresolved reference should prevent import")
	}
	if saved, err := service.List(ctx); err != nil || len(saved) != 0 {
		t.Fatalf("partial import was committed: %+v, %v", saved, err)
	}
}

func TestImportExplicitProxyJumpOverrides(t *testing.T) {
	service, _, _, _ := newTestService(t)
	preview := previewConfig(t, service, "Host gateway\nHostName gateway.example.test\nUser deploy\nHost target\nProxyJump operator@gateway:2222\n")
	if len(preview.Candidates) != 3 || preview.Candidates[2].Profile.Username != "operator" || preview.Candidates[2].Profile.Port != 2222 || preview.Candidates[2].Profile.Host != "gateway.example.test" {
		t.Fatalf("explicit jump overrides not resolved: %+v", preview)
	}
	if preview.Candidates[1].Jumps[0].CandidateKey != preview.Candidates[2].Key {
		t.Fatal("target does not reference generated jump profile")
	}
}
