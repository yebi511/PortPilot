package connections

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/yebi511/PortPilot/internal/sshroute"
	"github.com/yebi511/PortPilot/internal/storage"
)

const DefaultConnectionLimit = 3
const DefaultSessionLimit = 4

var ErrPoolClosed = errors.New("连接池已关闭")
var ErrCapacity = errors.New("SSH 连接容量暂时不足")
var ErrSuspended = errors.New("SSH 连接因系统休眠暂停")

type physicalConnection struct {
	key          [32]byte
	fingerprints []string
	hosts        []string
	limits       map[string]int
	profiles     []storage.ServerProfile
	route        *sshroute.Route
	sessions     map[*Session]bool // true while leased
	opening      int
	maxSessions  int
	browserRefs  int
	idleSince    time.Time
	closing      bool
	reclaimed    bool
}

type Pool struct {
	connector     *Connector
	idle          time.Duration
	ctx           context.Context
	cancel        context.CancelFunc
	mu            sync.Mutex
	entries       []*physicalConnection
	changed       chan struct{}
	suspended     bool
	profileLimits map[limitIdentity]int
}

type limitIdentity struct {
	id, host string
	port     int
}

func connectionLimitIdentity(profile storage.ServerProfile) limitIdentity {
	return limitIdentity{profile.ID, profile.Host, profile.Port}
}

func NewPool(connector *Connector, idle time.Duration) *Pool {
	if idle <= 0 {
		idle = 2 * time.Minute
	}
	ctx, cancel := context.WithCancel(context.Background())
	p := &Pool{connector: connector, idle: idle, ctx: ctx, cancel: cancel, changed: make(chan struct{}), profileLimits: make(map[limitIdentity]int)}
	go p.reap()
	return p
}

type Lease struct {
	Session *Session
	pool    *Pool
	entry   *physicalConnection
	once    sync.Once
}

func (l *Lease) Release() {
	l.once.Do(func() { l.pool.release(l.entry, l.Session) })
}

func (l *Lease) RouteDone() <-chan struct{} { return l.entry.route.Done() }

func (l *Lease) Fingerprints() []string { return append([]string(nil), l.entry.fingerprints...) }

// routeIdentity includes connection identity and credential references, but
// excludes display names and mutable scheduling settings.
func routeIdentity(profiles []storage.ServerProfile, fingerprints []string) [32]byte {
	type identity struct {
		ID, Host, Username, Key, Credential, Fingerprint string
		Port                                             int
		Auth                                             storage.AuthMethod
	}
	ids := make([]identity, 0, len(profiles))
	for index, profile := range profiles {
		ids = append(ids, identity{profile.ID, profile.Host, profile.Username, profile.PrivateKeyPath,
			profile.CredentialID, fingerprints[index], profile.Port, profile.AuthMethod})
	}
	encoded, _ := json.Marshal(ids)
	return sha256.Sum256(encoded)
}

func routeHosts(profiles []storage.ServerProfile) ([]string, map[string]int) {
	hosts := make([]string, 0, len(profiles))
	limits := make(map[string]int)
	for _, profile := range profiles {
		host := net.JoinHostPort(strings.ToLower(strings.TrimSuffix(profile.Host, ".")), strconv.Itoa(profile.Port))
		limit := profile.ConnectionLimit
		if limit <= 0 {
			limit = DefaultConnectionLimit
		}
		if previous, ok := limits[host]; !ok || limit < previous {
			limits[host] = limit
		}
		hosts = append(hosts, host)
	}
	return hosts, limits
}

// UpdateProfileLimit applies a saved limit to existing and future leases,
// without closing active transports or changing their authenticated endpoints.
func (p *Pool) UpdateProfileLimit(profile storage.ServerProfile) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.profileLimits[connectionLimitIdentity(profile)] = profile.ConnectionLimit
	for _, entry := range p.entries {
		p.applyLimitsLocked(entry.profiles)
		_, entry.limits = routeHosts(entry.profiles)
	}
	p.signalLocked()
}

func (p *Pool) applyLimitsLocked(profiles []storage.ServerProfile) {
	for index, profile := range profiles {
		if limit, ok := p.profileLimits[connectionLimitIdentity(profile)]; ok {
			profiles[index].ConnectionLimit = limit
		}
	}
}

func (p *Pool) signalLocked() {
	close(p.changed)
	p.changed = make(chan struct{})
}

func isClosed(done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	default:
		return false
	}
}

func (p *Pool) release(entry *physicalConnection, session *Session) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, exists := entry.sessions[session]; exists {
		if isClosed(session.Done()) {
			delete(entry.sessions, session)
		} else {
			entry.sessions[session] = false
		}
		entry.idleSince = time.Now()
		p.signalLocked()
	}
}

// An open browser tab needs its authenticated route even between requests.
// Retention is independent of SFTP session leases.
func (p *Pool) retainBrowser(entry *physicalConnection) {
	p.mu.Lock()
	defer p.mu.Unlock()
	entry.browserRefs++
}

func (p *Pool) releaseBrowser(entry *physicalConnection) {
	p.mu.Lock()
	defer p.mu.Unlock()
	entry.browserRefs--
	if entry.browserRefs == 0 {
		entry.idleSince = time.Now()
		p.signalLocked()
	}
}

func (p *Pool) wasReclaimed(entry *physicalConnection) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return entry.reclaimed
}

func (p *Pool) removeLocked(entry *physicalConnection) bool {
	for index, current := range p.entries {
		if current == entry {
			p.entries = append(p.entries[:index], p.entries[index+1:]...)
			p.signalLocked()
			return true
		}
	}
	return false
}

func (p *Pool) remove(entry *physicalConnection) {
	if entry.route != nil {
		_ = entry.route.Close()
		<-entry.route.Done()
	}
	p.mu.Lock()
	p.removeLocked(entry)
	p.mu.Unlock()
}

func entryIdle(entry *physicalConnection) bool {
	if entry.opening > 0 || entry.closing || entry.route == nil || isClosed(entry.route.Done()) {
		return false
	}
	for _, busy := range entry.sessions {
		if busy {
			return false
		}
	}
	return true
}

func (p *Pool) blockedHostsLocked(hosts []string, limits map[string]int) map[string]bool {
	counts := make(map[string]int)
	effective := make(map[string]int, len(limits))
	for host, limit := range limits {
		effective[host] = limit
	}
	for _, entry := range p.entries {
		for _, host := range entry.hosts {
			counts[host]++
			if limit, ok := effective[host]; ok && entry.limits[host] < limit {
				effective[host] = entry.limits[host]
			}
		}
	}
	blocked := make(map[string]bool)
	for _, host := range hosts {
		counts[host]++
		if counts[host] > effective[host] {
			blocked[host] = true
		}
	}
	return blocked
}

func (p *Pool) reclaimLocked(blocked map[string]bool) *physicalConnection {
	var candidate *physicalConnection
	for _, entry := range p.entries {
		if !entryIdle(entry) {
			continue
		}
		for _, host := range entry.hosts {
			if blocked[host] && (candidate == nil || entry.browserRefs < candidate.browserRefs) {
				candidate = entry
			}
		}
	}
	if candidate != nil {
		// A strict host limit may require releasing a route even while a
		// tab is open. The tab can reacquire it on its next request.
		candidate.closing = true
		candidate.reclaimed = true
	}
	return candidate
}

// Acquire reserves all hosts on a route atomically. Saturated routes may reuse
// an existing authenticated route via a separate SFTP channel. Waiters do not
// reserve partial capacity, so other servers can continue independently.
func (p *Pool) Acquire(ctx context.Context, profiles []storage.ServerProfile, secrets map[string]string) (*Lease, error) {
	return p.acquire(ctx, profiles, secrets, true, nil)
}

// TryAcquire allows the transfer scheduler to run other eligible tasks when
// the requested route has no available connection or session capacity.
func (p *Pool) TryAcquire(ctx context.Context, profiles []storage.ServerProfile, secrets map[string]string) (*Lease, error) {
	return p.acquire(ctx, profiles, secrets, false, nil)
}

func (p *Pool) TryAcquireVerified(ctx context.Context, profiles []storage.ServerProfile, secrets map[string]string, fingerprints []string) (*Lease, error) {
	return p.acquire(ctx, profiles, secrets, false, fingerprints)
}

func (p *Pool) acquire(ctx context.Context, profiles []storage.ServerProfile, secrets map[string]string, wait bool, expected []string) (*Lease, error) {
	if len(profiles) == 0 {
		return nil, errors.New("SSH connection route is empty")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(p.ctx, cancel)
	defer stop()
	fingerprints, err := p.connector.trust.Fingerprints(ctx, profiles)
	if err != nil {
		return nil, err
	}
	if expected != nil && !slices.Equal(expected, fingerprints) {
		return nil, ErrTrustedIdentityChanged
	}
	key := routeIdentity(profiles, fingerprints)
	profiles = append([]storage.ServerProfile(nil), profiles...)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		p.mu.Lock()
		if p.ctx.Err() != nil {
			p.mu.Unlock()
			return nil, ErrPoolClosed
		}
		if p.suspended {
			p.mu.Unlock()
			return nil, ErrSuspended
		}
		p.applyLimitsLocked(profiles)
		hosts, limits := routeHosts(profiles)
		required := make(map[string]int)
		for _, host := range hosts {
			required[host]++
			if required[host] > limits[host] {
				p.mu.Unlock()
				return nil, errors.New("SSH 路径需要的连接数超过主机连接上限")
			}
		}
		var multiplex *physicalConnection
		for _, entry := range p.entries {
			if entry.key != key || entry.route == nil || entry.closing || isClosed(entry.route.Done()) {
				continue
			}
			for session, busy := range entry.sessions {
				if isClosed(session.Done()) {
					delete(entry.sessions, session)
				} else if !busy {
					entry.sessions[session] = true
					p.mu.Unlock()
					return &Lease{Session: session, pool: p, entry: entry}, nil
				}
			}
			// The initial channel belongs to the dialer until the first lease
			// succeeds. Do not share a route that the dialer may still cancel.
			if len(entry.sessions) == 0 && entry.opening > 0 {
				continue
			}
			if len(entry.sessions)+entry.opening < entry.maxSessions {
				multiplex = entry
			}
		}
		blocked := p.blockedHostsLocked(hosts, limits)
		if len(blocked) == 0 {
			entry := &physicalConnection{key: key, fingerprints: fingerprints, hosts: hosts, limits: limits, profiles: append([]storage.ServerProfile(nil), profiles...), opening: 1, maxSessions: DefaultSessionLimit, sessions: make(map[*Session]bool)}
			p.entries = append(p.entries, entry)
			p.mu.Unlock()
			return p.dial(ctx, entry, profiles, secrets, fingerprints)
		}
		if multiplex != nil {
			multiplex.opening++
			p.mu.Unlock()
			lease, err := p.openSharedLease(ctx, multiplex)
			if err == nil {
				return lease, nil
			}
			// A server may limit SSH session channels more tightly than its
			// connection limit. Continue waiting for an existing idle channel.
			if isClosed(multiplex.route.Done()) || ctx.Err() != nil {
				return nil, err
			}
			continue
		}
		if reclaim := p.reclaimLocked(blocked); reclaim != nil {
			p.mu.Unlock()
			p.remove(reclaim)
			continue
		}
		if !wait {
			p.mu.Unlock()
			return nil, ErrCapacity
		}
		changed := p.changed
		p.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (p *Pool) dial(ctx context.Context, entry *physicalConnection, profiles []storage.ServerProfile, secrets map[string]string, fingerprints []string) (*Lease, error) {
	route, err := p.connector.dial(ctx, profiles, secrets, fingerprints)
	if err != nil {
		p.remove(entry)
		return nil, err
	}
	p.mu.Lock()
	entry.route = route
	closed := p.ctx.Err() != nil
	suspended := p.suspended || entry.closing
	p.mu.Unlock()
	if closed {
		p.remove(entry)
		return nil, ErrPoolClosed
	}
	if suspended {
		p.remove(entry)
		return nil, ErrSuspended
	}
	route.KeepAlive(30*time.Second, 10*time.Second)
	go func() {
		<-route.Done()
		p.remove(entry)
	}()
	lease, err := p.openLease(ctx, entry)
	if err != nil {
		p.remove(entry)
	}
	return lease, err
}

// Suspend invalidates all pre-sleep transports and prevents new leases until
// wake. Dialing routes are also marked closing before they can be leased.
func (p *Pool) Suspend() {
	p.mu.Lock()
	p.suspended = true
	var routes []*physicalConnection
	for _, entry := range p.entries {
		entry.closing = true
		if entry.route != nil {
			routes = append(routes, entry)
		}
	}
	p.signalLocked()
	p.mu.Unlock()
	for _, entry := range routes {
		go p.remove(entry)
	}
}

func (p *Pool) Resume() {
	p.mu.Lock()
	p.suspended = false
	p.signalLocked()
	p.mu.Unlock()
}

// NewSession cannot be canceled independently until the server answers.
// Let the pool finish opening the channel even if its original caller leaves.
func (p *Pool) openSharedLease(ctx context.Context, entry *physicalConnection) (*Lease, error) {
	type result struct {
		lease *Lease
		err   error
	}
	ready := make(chan result)
	go func() {
		lease, err := p.openLease(p.ctx, entry)
		select {
		case ready <- result{lease, err}:
		case <-ctx.Done():
			if lease != nil {
				lease.Release()
			}
		}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case opened := <-ready:
		return opened.lease, opened.err
	}
}

func (p *Pool) openLease(ctx context.Context, entry *physicalConnection) (*Lease, error) {
	session, err := openSFTP(ctx, entry.route, false)
	p.mu.Lock()
	entry.opening--
	if err == nil && p.ctx.Err() == nil && !entry.closing && !isClosed(entry.route.Done()) && ctx.Err() == nil {
		entry.sessions[session] = true
		p.signalLocked()
		p.mu.Unlock()
		go func() {
			<-session.Done()
			p.mu.Lock()
			delete(entry.sessions, session)
			entry.idleSince = time.Now()
			p.signalLocked()
			p.mu.Unlock()
		}()
		return &Lease{Session: session, pool: p, entry: entry}, nil
	}
	if err != nil {
		entry.maxSessions = max(1, len(entry.sessions))
	}
	p.signalLocked()
	p.mu.Unlock()
	if session != nil {
		session.Close()
	}
	if err == nil {
		err = errors.New("SFTP session closed before it could be leased")
	}
	return nil, err
}

func (p *Pool) reap() {
	ticker := time.NewTicker(min(p.idle, time.Second))
	defer ticker.Stop()
	for {
		select {
		case <-p.ctx.Done():
			return
		case now := <-ticker.C:
			p.mu.Lock()
			var expired []*physicalConnection
			for index := len(p.entries) - 1; index >= 0; index-- {
				entry := p.entries[index]
				if entry.browserRefs == 0 && entryIdle(entry) && !entry.idleSince.IsZero() && now.Sub(entry.idleSince) >= p.idle {
					entry.closing = true
					expired = append(expired, entry)
				}
			}
			p.mu.Unlock()
			for _, entry := range expired {
				p.remove(entry)
			}
		}
	}
}

func (p *Pool) Close() {
	p.cancel()
	p.mu.Lock()
	entries := append([]*physicalConnection(nil), p.entries...)
	p.entries = nil
	p.signalLocked()
	var routes []*sshroute.Route
	for _, entry := range entries {
		if entry.route != nil {
			routes = append(routes, entry.route)
		}
	}
	p.mu.Unlock()
	for _, route := range routes {
		_ = route.Close()
	}
}
