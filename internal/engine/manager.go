package engine

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// Manager shares one open connection per profile, caps how many stay open, and closes those
// left idle. Opening a connection holds no lock, so a slow server delays only its own profile.
type Manager struct {
	e     *Engine
	max   int
	idle  time.Duration
	now   func() time.Time
	mu    sync.Mutex
	conns map[string]*managed
}

type managed struct {
	ready    chan struct{} // closed once the open finished; conn and err are set then
	conn     *Conn
	err      error
	refs     int
	lastUsed time.Time
	gone     bool // out of the map: closes on its last release
	closed   bool
}

func NewManager(e *Engine, maxOpen int, idle time.Duration) *Manager {
	return &Manager{e: e, max: maxOpen, idle: idle, now: time.Now, conns: map[string]*managed{}}
}

func (c *managed) opened() bool {
	select {
	case <-c.ready:
		return c.conn != nil
	default:
		return false
	}
}

// Acquire returns the profile's connection, opening it if needed. Call the release function
// when done. It is safe to release only once. A request for a profile that is still opening
// waits for that open.
func (m *Manager) Acquire(ctx context.Context, profile string) (*Conn, func(), error) {
	m.mu.Lock()
	entry, ok := m.conns[profile]
	if ok && entry.opened() && entry.conn.Lost() {
		m.drop(profile, entry)
		ok = false
	}
	if !ok {
		if len(m.conns) >= m.max && !m.evictOldest() {
			n := len(m.conns)
			m.mu.Unlock()
			return nil, nil, fmt.Errorf("%w: %d in use", ErrTooManyConns, n)
		}
		entry = &managed{ready: make(chan struct{})}
		m.conns[profile] = entry
		entry.refs++
		m.mu.Unlock()
		c, err := m.e.Open(ctx, profile)
		m.mu.Lock()
		entry.conn, entry.err = c, err
		close(entry.ready)
		if err != nil {
			if m.conns[profile] == entry {
				delete(m.conns, profile)
			}
			entry.refs--
			m.mu.Unlock()
			return nil, nil, err
		}
	} else {
		entry.refs++
		m.mu.Unlock()
		select {
		case <-entry.ready:
		case <-ctx.Done():
			m.release(entry)
			return nil, nil, ctx.Err()
		}
		if entry.err != nil {
			m.release(entry)
			if errors.Is(entry.err, context.Canceled) && ctx.Err() == nil {
				return m.Acquire(ctx, profile) // the request that was opening it gave up, not this one
			}
			return nil, nil, entry.err
		}
		m.mu.Lock()
	}
	entry.lastUsed = m.now()
	m.mu.Unlock()
	var once sync.Once
	return entry.conn, func() { once.Do(func() { m.release(entry) }) }, nil
}

func (m *Manager) release(entry *managed) {
	m.mu.Lock()
	defer m.mu.Unlock()
	entry.refs--
	entry.lastUsed = m.now()
	if entry.gone && entry.refs == 0 {
		entry.close()
	}
}

func (c *managed) close() {
	if c.conn != nil && !c.closed {
		c.closed = true
		c.conn.Close()
	}
}

// drop takes an entry out of the map. It closes now if unused, else on its last release.
func (m *Manager) drop(profile string, entry *managed) {
	delete(m.conns, profile)
	entry.gone = true
	if entry.refs == 0 {
		entry.close()
	}
}

// Current reports whether c is still the connection new requests for its profile get. It is
// not once the profile was forgotten, after a change, or the connection was lost.
func (m *Manager) Current(c *Conn) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	entry, ok := m.conns[c.profile.Name]
	return ok && entry.opened() && entry.conn == c && !c.Lost()
}

func (m *Manager) evictOldest() bool {
	var oldest string
	for name, c := range m.conns {
		if c.refs == 0 && c.opened() && (oldest == "" || c.lastUsed.Before(m.conns[oldest].lastUsed)) {
			oldest = name
		}
	}
	if oldest == "" {
		return false
	}
	m.drop(oldest, m.conns[oldest])
	return true
}

// CloseIdle closes unused connections past the idle limit, and lost ones.
func (m *Manager) CloseIdle() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for name, c := range m.conns {
		if c.refs == 0 && c.opened() && (m.now().Sub(c.lastUsed) >= m.idle || c.conn.Lost()) {
			m.drop(name, c)
		}
	}
}

// Forget stops handing out a profile's connection, so changed settings take effect on the
// next request. The connection closes at once if unused, else on its last release.
func (m *Manager) Forget(profile string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c, ok := m.conns[profile]; ok {
		m.drop(profile, c)
	}
}

// Close closes every connection, those in use too.
func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for name, c := range m.conns {
		m.drop(name, c)
		c.close()
	}
}
