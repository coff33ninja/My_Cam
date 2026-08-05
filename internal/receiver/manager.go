package receiver

import (
	"sync"

	"github.com/pion/webrtc/v4"
)

// Manager owns the shared WebRTC API and all active sessions.
type Manager struct {
	api *webrtc.API

	mu  sync.RWMutex
	ses map[string]*Session
}

func NewManager() (*Manager, error) {
	me := &webrtc.MediaEngine{}
	if err := me.RegisterDefaultCodecs(); err != nil {
		return nil, err
	}
	api := webrtc.NewAPI(webrtc.WithMediaEngine(me))
	return &Manager{api: api, ses: make(map[string]*Session)}, nil
}

// NewSession creates and registers a new peer session.
func (m *Manager) NewSession() (*Session, error) {
	id := randomID()
	s, err := newSession(id, m)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	m.ses[id] = s
	m.mu.Unlock()
	return s, nil
}

// Get returns the session with the given id, or nil.
func (m *Manager) Get(id string) *Session {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.ses[id]
}

// Remove deregisters a session.
func (m *Manager) Remove(id string) {
	m.mu.Lock()
	delete(m.ses, id)
	m.mu.Unlock()
}

// List returns a snapshot of all sessions.
func (m *Manager) List() []*Session {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*Session, 0, len(m.ses))
	for _, s := range m.ses {
		out = append(out, s)
	}
	return out
}
