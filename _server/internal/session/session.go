// Package session 维护客户端连接与会话状态（登录后的账号绑定、地图/房间引用等）。
package session

import (
	"net"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// Conn 包装一条已接入的客户端连接。
type Conn struct {
	ID       uint64
	Remote   string
	OpenedAt time.Time
	Net      net.Conn

	mu    sync.Mutex
	state map[string]any
	note  string
}

func (c *Conn) Set(key string, v any) {
	c.mu.Lock()
	if c.state == nil {
		c.state = map[string]any{}
	}
	c.state[key] = v
	c.mu.Unlock()
}

func (c *Conn) Get(key string) (any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.state[key]
	return v, ok
}

func (c *Conn) Note(s string) {
	c.mu.Lock()
	c.note = s
	c.mu.Unlock()
}

func (c *Conn) Info() (note string, keys int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.note, len(c.state)
}

// Manager 是并发安全的连接注册表。
type Manager struct {
	mu    sync.RWMutex
	m     map[uint64]*Conn
	seq   atomic.Uint64
	peak  int
	total atomic.Uint64
}

func NewManager() *Manager {
	return &Manager{m: map[uint64]*Conn{}}
}

func (mg *Manager) Add(nc net.Conn) *Conn {
	c := &Conn{
		ID:       mg.seq.Add(1),
		Remote:   nc.RemoteAddr().String(),
		OpenedAt: time.Now(),
		Net:      nc,
	}
	mg.mu.Lock()
	mg.m[c.ID] = c
	if len(mg.m) > mg.peak {
		mg.peak = len(mg.m)
	}
	mg.mu.Unlock()
	mg.total.Add(1)
	return c
}

func (mg *Manager) Remove(id uint64) {
	mg.mu.Lock()
	delete(mg.m, id)
	mg.mu.Unlock()
}

func (mg *Manager) Count() int {
	mg.mu.RLock()
	defer mg.mu.RUnlock()
	return len(mg.m)
}

func (mg *Manager) Peak() int {
	mg.mu.RLock()
	defer mg.mu.RUnlock()
	return mg.peak
}

func (mg *Manager) Total() uint64 { return mg.total.Load() }

type Brief struct {
	ID       uint64    `json:"id"`
	Remote   string    `json:"remote"`
	OpenedAt time.Time `json:"opened_at"`
	Note     string    `json:"note,omitempty"`
}

// List 返回当前连接的只读快照。
func (mg *Manager) List() []Brief {
	mg.mu.RLock()
	defer mg.mu.RUnlock()
	out := make([]Brief, 0, len(mg.m))
	for _, c := range mg.m {
		note, _ := c.Info()
		out = append(out, Brief{ID: c.ID, Remote: c.Remote, OpenedAt: c.OpenedAt, Note: note})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// CloseAll 用于停机。
func (mg *Manager) CloseAll() int {
	mg.mu.Lock()
	conns := make([]*Conn, 0, len(mg.m))
	for _, c := range mg.m {
		conns = append(conns, c)
	}
	mg.m = map[uint64]*Conn{}
	mg.mu.Unlock()
	for _, c := range conns {
		_ = c.Net.Close()
	}
	return len(conns)
}
