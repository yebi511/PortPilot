package connections

import (
	"context"
	"errors"
	"sync"

	"github.com/google/uuid"
	"github.com/yebi511/PortPilot/internal/filesystem"
	"github.com/yebi511/PortPilot/internal/storage"
)

type ConnectionStatus string

const (
	StatusConnecting   ConnectionStatus = "connecting"
	StatusReady        ConnectionStatus = "ready"
	StatusDisconnected ConnectionStatus = "disconnected"
	StatusFailed       ConnectionStatus = "failed"
)

type ConnectionState struct {
	ID             string                   `json:"id"`
	ServerID       string                   `json:"serverId"`
	Status         ConnectionStatus         `json:"status"`
	Error          string                   `json:"error"`
	HostKey        *HostKeyChallenge        `json:"hostKey"`
	Authentication *AuthenticationChallenge `json:"authentication"`
}

type logicalConnection struct {
	state        ConnectionState
	route        []storage.ServerProfile
	secrets      map[string]string
	ctx          context.Context
	cancel       context.CancelFunc
	physical     *physicalConnection
	stopWatching context.CancelFunc
	fingerprints []string
}

type Manager struct {
	pool    *Pool
	mu      sync.Mutex
	logical map[string]*logicalConnection
}

func NewManager(pool *Pool) *Manager {
	return &Manager{pool: pool, logical: make(map[string]*logicalConnection)}
}

func (m *Manager) Create(route []storage.ServerProfile) (ConnectionState, error) {
	if len(route) == 0 {
		return ConnectionState{}, errors.New("连接路径为空")
	}
	ctx, cancel := context.WithCancel(context.Background())
	state := ConnectionState{ID: uuid.NewString(), ServerID: route[len(route)-1].ID, Status: StatusDisconnected}
	connection := &logicalConnection{state: state, route: append([]storage.ServerProfile(nil), route...), secrets: make(map[string]string), ctx: ctx, cancel: cancel}
	m.mu.Lock()
	m.logical[state.ID] = connection
	m.mu.Unlock()
	return state, nil
}

func (m *Manager) State(id string) (ConnectionState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	connection := m.logical[id]
	if connection == nil {
		return ConnectionState{}, errors.New("连接标签页已关闭")
	}
	return connection.state, nil
}

func (m *Manager) DismissPrompt(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if connection := m.logical[id]; connection != nil {
		connection.state.HostKey = nil
		connection.state.Authentication = nil
	}
}

// Snapshot returns the logical connection's immutable path and in-memory
// credential overrides for a newly created transfer. The queue owns its copy
// independently of the lifetime of the browser tab.
func (m *Manager) Snapshot(id string) ([]storage.ServerProfile, map[string]string, []string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	connection := m.logical[id]
	if connection == nil {
		return nil, nil, nil, errors.New("连接标签页已关闭")
	}
	if len(connection.fingerprints) != len(connection.route) {
		return nil, nil, nil, errors.New("请先完成服务器身份验证")
	}
	route := append([]storage.ServerProfile(nil), connection.route...)
	secrets := make(map[string]string, len(connection.secrets))
	for profile, credential := range connection.secrets {
		secrets[profile] = credential
	}
	return route, secrets, append([]string(nil), connection.fingerprints...), nil
}

func (m *Manager) Connect(ctx context.Context, id string, secrets map[string]string) (filesystem.Directory, error) {
	m.mu.Lock()
	connection := m.logical[id]
	if connection == nil {
		m.mu.Unlock()
		return filesystem.Directory{}, errors.New("连接标签页已关闭")
	}
	for profile, credential := range secrets {
		connection.secrets[profile] = credential
	}
	connection.state.Status = StatusConnecting
	connection.state.HostKey = nil
	connection.state.Authentication = nil
	initial := connection.route[len(connection.route)-1].InitialRemoteDirectory
	m.mu.Unlock()
	var directory filesystem.Directory
	err := m.WithSession(ctx, id, func(ctx context.Context, session *Session) error {
		var err error
		directory, err = session.InitialDirectory(ctx, initial)
		return err
	})
	return directory, err
}

func (m *Manager) WithSession(ctx context.Context, id string, action func(context.Context, *Session) error) error {
	m.mu.Lock()
	connection := m.logical[id]
	if connection == nil {
		m.mu.Unlock()
		return errors.New("连接标签页已关闭")
	}
	route := connection.route
	secrets := make(map[string]string, len(connection.secrets))
	for profile, credential := range connection.secrets {
		secrets[profile] = credential
	}
	m.mu.Unlock()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(connection.ctx, cancel)
	defer stop()
	lease, err := m.pool.Acquire(ctx, route, secrets)
	if err != nil {
		m.updateState(connection, StatusFailed, err, nil)
		return err
	}
	defer lease.Release()
	m.mu.Lock()
	if m.logical[id] == connection {
		connection.fingerprints = lease.Fingerprints()
	}
	m.mu.Unlock()
	m.updateState(connection, StatusReady, nil, lease.entry)
	err = action(ctx, lease.Session)
	if IsTransient(err) {
		// Retire a failed channel before the next request obtains another
		// lease. Other channels on a healthy route stay available.
		lease.Session.Close()
	}
	if err != nil && (IsTransient(err) || isClosed(lease.RouteDone())) {
		m.updateState(connection, StatusDisconnected, err, nil)
	}
	return err
}

func (m *Manager) updateState(connection *logicalConnection, status ConnectionStatus, err error, physical *physicalConnection) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.logical[connection.state.ID] != connection {
		return
	}
	connection.state.Status = status
	connection.state.Error = ""
	connection.state.HostKey = nil
	connection.state.Authentication = nil
	if err != nil {
		connection.state.Error = err.Error()
		errors.As(err, &connection.state.HostKey)
		errors.As(err, &connection.state.Authentication)
	}
	m.setPhysicalLocked(connection, physical)
}

func (m *Manager) setPhysicalLocked(connection *logicalConnection, physical *physicalConnection) {
	if connection.physical == physical {
		return
	}
	if connection.physical != nil {
		connection.stopWatching()
		m.pool.releaseBrowser(connection.physical)
		connection.stopWatching = nil
	}
	connection.physical = physical
	if physical != nil {
		m.pool.retainBrowser(physical)
		ctx, cancel := context.WithCancel(connection.ctx)
		connection.stopWatching = cancel
		go m.watch(ctx, connection, physical)
	}
}

func (m *Manager) watch(ctx context.Context, connection *logicalConnection, physical *physicalConnection) {
	select {
	case <-ctx.Done():
		return
	case <-physical.route.Done():
		m.mu.Lock()
		defer m.mu.Unlock()
		if ctx.Err() == nil && m.logical[connection.state.ID] == connection && connection.physical == physical {
			// Capacity reclamation is intentional. Keep the browser usable
			// so its next operation can transparently acquire a route again.
			if !m.pool.wasReclaimed(physical) {
				connection.state.Status = StatusDisconnected
				connection.state.Error = "SSH 连接已断开"
			}
			m.setPhysicalLocked(connection, nil)
		}
	}
}

func (m *Manager) CloseLogical(id string) {
	m.mu.Lock()
	connection := m.logical[id]
	if connection != nil {
		delete(m.logical, id)
		clear(connection.secrets)
		m.setPhysicalLocked(connection, nil)
		connection.cancel()
	}
	m.mu.Unlock()
}

func (m *Manager) Close() {
	m.mu.Lock()
	for id, connection := range m.logical {
		delete(m.logical, id)
		clear(connection.secrets)
		m.setPhysicalLocked(connection, nil)
		connection.cancel()
	}
	m.mu.Unlock()
	m.pool.Close()
}
