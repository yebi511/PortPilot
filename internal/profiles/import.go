package profiles

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"os/user"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
	"github.com/yebi511/PortPilot/internal/opensshconfig"
	"github.com/yebi511/PortPilot/internal/storage"
)

type ImportJump struct {
	Alias        string `json:"alias"`
	CandidateKey string `json:"candidateKey"`
	ExistingID   string `json:"existingId"`
}

type ImportCandidate struct {
	Key       string                  `json:"key"`
	Profile   storage.ServerProfile   `json:"profile"`
	Jumps     []ImportJump            `json:"jumps"`
	Warnings  []string                `json:"warnings"`
	Conflicts []storage.ServerProfile `json:"conflicts"`
}

type ImportPreview struct {
	Candidates []ImportCandidate `json:"candidates"`
	Warnings   []string          `json:"warnings"`
}

type ImportSelection struct {
	Key        string                `json:"key"`
	Action     string                `json:"action"`
	ExistingID string                `json:"existingId"`
	Profile    storage.ServerProfile `json:"profile"`
	Jumps      []ImportJump          `json:"jumps"`
}

type ImportResult struct {
	Profiles []storage.ServerProfile `json:"profiles"`
	Warning  string                  `json:"warning"`
}

// PreviewImport reads the configuration only. The UI presents all warnings and
// existing-profile conflicts before the user confirms a set of import choices.
func (s *Service) PreviewImport(ctx context.Context, configPath string) (ImportPreview, error) {
	if !filepath.IsAbs(configPath) {
		return ImportPreview{}, errors.New("select an absolute SSH config file path")
	}
	file, err := os.Open(configPath)
	if err != nil {
		return ImportPreview{}, err
	}
	defer file.Close()
	home, err := os.UserHomeDir()
	if err != nil {
		return ImportPreview{}, err
	}
	username := os.Getenv("USER")
	if current, err := user.Current(); err == nil {
		username = current.Username
	}
	parsed, err := opensshconfig.Parse(file, opensshconfig.Environment{Home: home, Username: username})
	if err != nil {
		return ImportPreview{}, err
	}
	existing, err := s.store.Profiles(ctx)
	if err != nil {
		return ImportPreview{}, err
	}
	return buildImportPreview(parsed, existing, username), nil
}

func buildImportPreview(config opensshconfig.Config, existing []storage.ServerProfile, defaultUser string) ImportPreview {
	preview := ImportPreview{Candidates: []ImportCandidate{}, Warnings: config.Warnings}
	indexes := make(map[string]int)
	definitions := make(map[string][]opensshconfig.Jump)
	addCandidate := func(candidate ImportCandidate, jumps []opensshconfig.Jump) {
		candidate.Conflicts = matchingNames(existing, candidate.Profile.Name)
		indexes[candidate.Key] = len(preview.Candidates)
		definitions[candidate.Key] = jumps
		preview.Candidates = append(preview.Candidates, candidate)
	}
	for _, host := range config.Hosts {
		profile := storage.ServerProfile{
			Name: host.Alias, Host: host.Hostname, Username: host.User, Port: host.Port,
			AuthMethod: storage.AuthAgent, JumpHostIDs: []string{},
		}
		if host.IdentityFile != "" {
			profile.AuthMethod = storage.AuthPrivateKey
			profile.PrivateKeyPath = host.IdentityFile
		}
		warnings := append([]string{}, host.Warnings...)
		if profile.PrivateKeyPath != "" && !filepath.IsAbs(profile.PrivateKeyPath) {
			warnings = append(warnings, "IdentityFile path needs review before import")
		}
		addCandidate(ImportCandidate{Key: strings.ToLower(host.Alias), Profile: profile, Jumps: []ImportJump{}, Warnings: warnings}, host.Jumps)
	}
	for i := 0; i < len(preview.Candidates); i++ {
		key := preview.Candidates[i].Key
		for _, jump := range definitions[key] {
			reference := ImportJump{Alias: jump.Host}
			var base storage.ServerProfile
			var nested []opensshconfig.Jump
			var inherited []ImportJump
			var baseFound bool
			if candidateIndex, ok := indexes[strings.ToLower(jump.Host)]; ok {
				base = preview.Candidates[candidateIndex].Profile
				nested = definitions[strings.ToLower(jump.Host)]
				baseFound = true
				if compatibleJump(base, jump) {
					reference.CandidateKey = preview.Candidates[candidateIndex].Key
				}
			} else if matches := matchingNames(existing, jump.Host); len(matches) == 1 {
				base = matches[0]
				baseFound = true
				for _, id := range base.JumpHostIDs {
					inherited = append(inherited, ImportJump{Alias: id, ExistingID: id})
				}
				if compatibleJump(base, jump) {
					reference.ExistingID = base.ID
				}
			} else if len(matches) > 1 {
				preview.Candidates[i].Warnings = append(preview.Candidates[i].Warnings, fmt.Sprintf("Multiple saved servers match jump host %q; choose one", jump.Host))
			}
			if reference.CandidateKey == "" && reference.ExistingID == "" && (baseFound || isExplicitJump(jump)) {
				if !baseFound {
					base = storage.ServerProfile{Host: jump.Host, Username: defaultUser, Port: 22, AuthMethod: storage.AuthAgent}
				}
				base.ID, base.CredentialID = "", ""
				base.JumpHostIDs = []string{}
				if jump.User != "" {
					base.Username = jump.User
				}
				if jump.Port != 0 {
					base.Port = jump.Port
				}
				base.Name = fmt.Sprintf("%s@%s:%d", base.Username, jump.Host, base.Port)
				derivedKey := "jump:" + strings.ToLower(base.Name)
				if _, exists := indexes[derivedKey]; !exists {
					addCandidate(ImportCandidate{Key: derivedKey, Profile: base, Jumps: inherited,
						Warnings: []string{"ProxyJump endpoint; confirm the generated server profile and its authentication settings"}}, nested)
				}
				reference.CandidateKey = derivedKey
			}
			if reference.CandidateKey == "" && reference.ExistingID == "" {
				preview.Candidates[i].Warnings = append(preview.Candidates[i].Warnings, fmt.Sprintf("Unresolved jump host %q; select a saved or imported server", jump.Host))
			}
			preview.Candidates[i].Jumps = append(preview.Candidates[i].Jumps, reference)
		}
	}
	return preview
}

func compatibleJump(profile storage.ServerProfile, jump opensshconfig.Jump) bool {
	return (jump.User == "" || jump.User == profile.Username) && (jump.Port == 0 || jump.Port == profile.Port)
}

func isExplicitJump(jump opensshconfig.Jump) bool {
	_, ipErr := netip.ParseAddr(jump.Host)
	return jump.User != "" || jump.Port != 0 || ipErr == nil || strings.Contains(jump.Host, ".")
}

func matchingNames(profiles []storage.ServerProfile, name string) []storage.ServerProfile {
	matches := make([]storage.ServerProfile, 0)
	for _, profile := range profiles {
		if strings.EqualFold(profile.Name, name) {
			matches = append(matches, profile)
		}
	}
	return matches
}

// ApplyImport allocates all selected IDs, resolves their jump references and
// validates all affected routes before committing the import atomically.
func (s *Service) ApplyImport(ctx context.Context, selections []ImportSelection) (ImportResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	existing, err := s.store.Profiles(ctx)
	if err != nil {
		return ImportResult{}, err
	}
	index := profileIndex(existing)
	ids := make(map[string]string, len(selections))
	chosenIDs := make(map[string]bool)
	chosenNames := append([]storage.ServerProfile{}, existing...)
	for _, selection := range selections {
		if selection.Key == "" {
			return ImportResult{}, errors.New("import candidate has no key")
		}
		if _, exists := ids[selection.Key]; exists {
			return ImportResult{}, fmt.Errorf("duplicate import candidate %q", selection.Key)
		}
		switch selection.Action {
		case "skip", "update":
			if selection.ExistingID == "" && selection.Action == "skip" {
				ids[selection.Key] = ""
				continue
			}
			if _, exists := index[selection.ExistingID]; !exists {
				return ImportResult{}, fmt.Errorf("missing selected server profile for %q", selection.Key)
			}
			ids[selection.Key] = selection.ExistingID
		case "import", "separate":
			ids[selection.Key] = uuid.NewString()
		default:
			return ImportResult{}, fmt.Errorf("invalid import decision for %q", selection.Key)
		}
		if selection.Action != "skip" {
			if chosenIDs[ids[selection.Key]] {
				return ImportResult{}, fmt.Errorf("multiple import candidates update the same profile")
			}
			chosenIDs[ids[selection.Key]] = true
		}
	}

	updates := make([]storage.ServerProfile, 0)
	for _, selection := range selections {
		if selection.Action == "skip" {
			continue
		}
		profile := selection.Profile
		profile.Name = strings.TrimSpace(profile.Name)
		profile.ID = ids[selection.Key]
		previous := index[profile.ID]
		if selection.Action == "import" && len(matchingNames(chosenNames, profile.Name)) > 0 {
			return ImportResult{}, fmt.Errorf("server name %q already exists; choose update or separate", profile.Name)
		}
		if selection.Action == "separate" {
			name := profile.Name
			for suffix := 2; len(matchingNames(chosenNames, profile.Name)) > 0; suffix++ {
				profile.Name = fmt.Sprintf("%s (%d)", name, suffix)
			}
		}
		profile.CredentialID = ""
		if previous.Host == profile.Host && previous.Port == profile.Port && previous.Username == profile.Username &&
			previous.AuthMethod == profile.AuthMethod && previous.PrivateKeyPath == profile.PrivateKeyPath {
			profile.CredentialID = previous.CredentialID
		}
		profile.JumpHostIDs = []string{}
		for _, jump := range selection.Jumps {
			id := jump.ExistingID
			if id != "" {
				if _, exists := index[id]; !exists {
					return ImportResult{}, fmt.Errorf("missing saved jump host %q", jump.Alias)
				}
			} else {
				id = ids[jump.CandidateKey]
			}
			if id == "" {
				return ImportResult{}, fmt.Errorf("unresolved jump host %q for %q", jump.Alias, profile.Name)
			}
			profile.JumpHostIDs = append(profile.JumpHostIDs, id)
		}
		if err := normalizeProfile(&profile, previous); err != nil {
			return ImportResult{}, fmt.Errorf("import %q: %w", profile.Name, err)
		}
		updates = append(updates, profile)
		chosenNames = append(chosenNames, profile)
	}
	combined := append(append([]storage.ServerProfile{}, existing...), updates...)
	for _, profile := range updates {
		if err := validateProfileRoutes(combined, profile); err != nil {
			return ImportResult{}, err
		}
	}
	if err := s.store.SaveProfiles(ctx, updates); err != nil {
		return ImportResult{}, err
	}
	result := ImportResult{Profiles: updates}
	if err := s.cleanupLocked(ctx); err != nil {
		result.Warning = "Profiles imported; obsolete Keychain credential cleanup is pending: " + err.Error()
	}
	return result, nil
}
