package opensshconfig

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

type Environment struct {
	Home     string
	Username string
}

type Jump struct {
	Host string
	User string
	Port int
}

type Host struct {
	Alias        string
	Hostname     string
	User         string
	Port         int
	IdentityFile string
	Jumps        []Jump
	Warnings     []string
}

type Config struct {
	Hosts    []Host
	Warnings []string
}

type directive struct {
	key  string
	args []string
	line int
}

type hostBlock struct {
	patterns   []string
	directives []directive
}

// Parse reads only the supplied configuration. Unsupported directives such as
// Include, Match and ProxyCommand are surfaced without reading other files or
// executing commands embedded in the configuration.
func Parse(reader io.Reader, env Environment) (Config, error) {
	blocks := []hostBlock{{patterns: []string{"*"}}}
	aliases := make([]string, 0)
	seen := make(map[string]bool)
	var warnings []string
	scanner := bufio.NewScanner(reader)
	line := 0
	conditional := false
	for scanner.Scan() {
		line++
		key, args, err := parseLine(scanner.Text())
		if err != nil {
			return Config{}, fmt.Errorf("SSH config line %d: %w", line, err)
		}
		if key == "" {
			continue
		}
		switch key {
		case "host":
			conditional = false
			blocks = append(blocks, hostBlock{patterns: args})
			for _, alias := range args {
				canonical := strings.ToLower(alias)
				if !strings.ContainsAny(alias, "*?!") && !seen[canonical] {
					seen[canonical] = true
					aliases = append(aliases, alias)
				}
			}
		case "match":
			conditional = true
			warnings = append(warnings, fmt.Sprintf("Line %d: Match conditions are not imported; review the affected connections", line))
		default:
			if !conditional {
				last := &blocks[len(blocks)-1]
				last.directives = append(last.directives, directive{key: key, args: args, line: line})
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return Config{}, err
	}
	config := Config{Hosts: make([]Host, 0, len(aliases)), Warnings: warnings}
	for _, alias := range aliases {
		host, err := resolveHost(alias, blocks, env)
		if err != nil {
			return Config{}, fmt.Errorf("host %q: %w", alias, err)
		}
		config.Hosts = append(config.Hosts, host)
	}
	return config, nil
}

func parseLine(line string) (string, []string, error) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return "", nil, nil
	}
	separator := strings.IndexFunc(line, func(r rune) bool { return unicode.IsSpace(r) || r == '=' })
	if separator < 0 {
		return "", nil, fmt.Errorf("missing value for %q", line)
	}
	key := strings.ToLower(line[:separator])
	rest := strings.TrimSpace(line[separator:])
	rest = strings.TrimSpace(strings.TrimPrefix(rest, "="))
	var args []string
	var token strings.Builder
	var quote rune
	started, escaped := false, false
	flush := func() {
		if started {
			args = append(args, token.String())
			token.Reset()
			started = false
		}
	}
	for _, r := range rest {
		if escaped {
			token.WriteRune(r)
			escaped = false
			started = true
			continue
		}
		if r == '\\' {
			escaped = true
			continue
		}
		if quote != 0 {
			if r == quote {
				quote = 0
			} else {
				token.WriteRune(r)
			}
			continue
		}
		if r == '"' || r == '\'' {
			quote = r
			started = true
			continue
		}
		if r == '#' && !started {
			break
		}
		if unicode.IsSpace(r) {
			flush()
			continue
		}
		started = true
		token.WriteRune(r)
	}
	if quote != 0 || escaped {
		return "", nil, fmt.Errorf("unterminated quoted or escaped value")
	}
	flush()
	if len(args) == 0 {
		return "", nil, fmt.Errorf("missing value for %q", key)
	}
	return key, args, nil
}

func matches(alias string, patterns []string) bool {
	matched := false
	for _, pattern := range patterns {
		negated := strings.HasPrefix(pattern, "!")
		pattern = strings.TrimPrefix(pattern, "!")
		quoted := regexp.QuoteMeta(pattern)
		quoted = strings.ReplaceAll(quoted, `\*`, `.*`)
		quoted = strings.ReplaceAll(quoted, `\?`, `.`)
		if regexp.MustCompile("(?i)^" + quoted + "$").MatchString(alias) {
			if negated {
				return false
			}
			matched = true
		}
	}
	return matched
}

func resolveHost(alias string, blocks []hostBlock, env Environment) (Host, error) {
	host := Host{Alias: alias, Hostname: alias, User: env.Username, Port: 22, Jumps: []Jump{}, Warnings: []string{}}
	values := make(map[string]string)
	var identities []string
	for _, block := range blocks {
		if !matches(alias, block.patterns) {
			continue
		}
		for _, option := range block.directives {
			switch option.key {
			case "hostname", "user", "port", "proxyjump":
				if len(option.args) != 1 {
					return Host{}, fmt.Errorf("line %d: %s requires one value", option.line, option.key)
				}
				if _, exists := values[option.key]; !exists {
					values[option.key] = option.args[0]
				}
			case "identityfile":
				if len(option.args) != 1 {
					return Host{}, fmt.Errorf("line %d: IdentityFile requires one value", option.line)
				}
				identities = append(identities, option.args[0])
			default:
				host.Warnings = append(host.Warnings, fmt.Sprintf("Line %d: unsupported directive %s", option.line, option.key))
			}
		}
	}
	if value := values["hostname"]; value != "" {
		host.Hostname = strings.ReplaceAll(value, "%h", alias)
	}
	if value := values["user"]; value != "" {
		host.User = value
	}
	if value := values["port"]; value != "" {
		port, err := parsePort(value)
		if err != nil {
			return Host{}, err
		}
		host.Port = port
	}
	if len(identities) > 0 && !strings.EqualFold(identities[0], "none") {
		host.IdentityFile = expandIdentity(identities[0], host, env)
	}
	if len(identities) > 1 {
		host.Warnings = append(host.Warnings, "Multiple IdentityFile entries; review the first imported key")
	}
	if value := values["proxyjump"]; value != "" && !strings.EqualFold(value, "none") {
		for _, entry := range strings.Split(value, ",") {
			jump, err := parseJump(entry)
			if err != nil {
				return Host{}, err
			}
			host.Jumps = append(host.Jumps, jump)
		}
	}
	return host, nil
}

func expandIdentity(value string, host Host, env Environment) string {
	value = strings.NewReplacer("%d", env.Home, "%h", host.Hostname, "%n", host.Alias,
		"%p", strconv.Itoa(host.Port), "%r", host.User, "%u", env.Username, "%%", "%").Replace(value)
	if strings.HasPrefix(value, "~/") {
		value = filepath.Join(env.Home, value[2:])
	}
	return value
}

func parsePort(value string) (int, error) {
	port, err := strconv.Atoi(value)
	if err != nil || port < 1 || port > 65535 {
		return 0, fmt.Errorf("invalid SSH port %q", value)
	}
	return port, nil
}

func parseJump(value string) (Jump, error) {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "ssh://") {
		uri, err := url.Parse(value)
		if err != nil || uri.Hostname() == "" || uri.Path != "" || uri.RawQuery != "" || uri.Fragment != "" {
			return Jump{}, fmt.Errorf("invalid ProxyJump URI %q", value)
		}
		jump := Jump{Host: uri.Hostname()}
		if uri.User != nil {
			if _, hasPassword := uri.User.Password(); hasPassword {
				return Jump{}, fmt.Errorf("ProxyJump URI must not contain a password")
			}
			jump.User = uri.User.Username()
		}
		if uri.Port() != "" {
			jump.Port, err = parsePort(uri.Port())
			if err != nil {
				return Jump{}, err
			}
		}
		return jump, nil
	}
	jump := Jump{}
	if i := strings.LastIndexByte(value, '@'); i >= 0 {
		jump.User, value = value[:i], value[i+1:]
	}
	if host, port, err := net.SplitHostPort(value); err == nil {
		jump.Host = host
		jump.Port, err = parsePort(port)
		if err != nil {
			return Jump{}, err
		}
	} else if _, err := netip.ParseAddr(strings.Trim(value, "[]")); err == nil {
		jump.Host = strings.Trim(value, "[]")
	} else if strings.ContainsRune(value, ':') {
		return Jump{}, fmt.Errorf("invalid ProxyJump address %q", value)
	} else {
		jump.Host = value
	}
	if jump.Host == "" || strings.ContainsFunc(jump.Host, unicode.IsSpace) {
		return Jump{}, fmt.Errorf("invalid ProxyJump host %q", value)
	}
	return jump, nil
}
