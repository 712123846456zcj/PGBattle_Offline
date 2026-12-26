// Package store 是本地 JSON 存档层：账号、玩家档案与全局元数据。
// 单文件 accounts.json + 原子写（temp + rename），避免进程被杀导致半截文件。
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const FileName = "accounts.json"

var (
	ErrNotFound      = errors.New("账号不存在")
	ErrNameTaken     = errors.New("用户名已存在")
	ErrEmptyUsername = errors.New("用户名不能为空")
)

// Account 是登录账号；游戏内档案先放在 Data 里，字段稳定后再提为结构体。
type Account struct {
	ID        int64          `json:"id"`
	Username  string         `json:"username"`
	Nickname  string         `json:"nickname"`
	SteamID   string         `json:"steam_id,omitempty"`
	CreatedAt time.Time      `json:"created_at"`
	LastLogin time.Time      `json:"last_login,omitempty"`
	Banned    bool           `json:"banned"`
	Data      map[string]any `json:"data,omitempty"`
}

type snapshot struct {
	Version  int                 `json:"version"`
	NextID   int64               `json:"next_id"`
	SavedAt  time.Time           `json:"saved_at"`
	Accounts map[string]*Account `json:"accounts"` // key = 十进制 ID
	Meta     map[string]any      `json:"meta,omitempty"`
	Dirty    bool                `json:"-"`
}

type DB struct {
	mu   sync.RWMutex
	path string
	snap snapshot
}

// Open 载入 dir/accounts.json，缺文件时建空库。
func Open(dir string) (*DB, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	db := &DB{path: filepath.Join(dir, FileName)}
	db.snap = snapshot{Version: 1, NextID: 1, Accounts: map[string]*Account{}, Meta: map[string]any{}}

	raw, err := os.ReadFile(db.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return db, nil
		}
		return nil, err
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &db.snap); err != nil {
			return nil, fmt.Errorf("解析 %s 失败: %w", db.path, err)
		}
	}
	if db.snap.Accounts == nil {
		db.snap.Accounts = map[string]*Account{}
	}
	if db.snap.Meta == nil {
		db.snap.Meta = map[string]any{}
	}
	if db.snap.NextID < 1 {
		db.snap.NextID = 1
	}
	return db, nil
}

func (db *DB) Path() string { return db.path }

// Save 原子落盘。调用方可随时调用（含退出前）。
func (db *DB) Save() error {
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.saveLocked()
}

func (db *DB) saveLocked() error {
	db.snap.SavedAt = time.Now()
	raw, err := json.MarshalIndent(&db.snap, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp := db.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, db.path); err != nil {
		return err
	}
	db.snap.Dirty = false
	return nil
}

func (db *DB) Dirty() bool {
	db.mu.RLock()
	defer db.mu.RUnlock()
	return db.snap.Dirty
}

func (db *DB) markDirtyLocked() { db.snap.Dirty = true }

// Create 新建账号；用户名不区分大小写唯一。
func (db *DB) Create(username, nickname string) (*Account, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return nil, ErrEmptyUsername
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	for _, a := range db.snap.Accounts {
		if strings.EqualFold(a.Username, username) {
			return nil, ErrNameTaken
		}
	}
	if nickname == "" {
		nickname = username
	}
	a := &Account{
		ID:        db.snap.NextID,
		Username:  username,
		Nickname:  nickname,
		CreatedAt: time.Now(),
		Data:      map[string]any{},
	}
	db.snap.NextID++
	db.snap.Accounts[fmt.Sprint(a.ID)] = a
	db.markDirtyLocked()
	cp := *a
	return &cp, nil
}

func (db *DB) ByID(id int64) (*Account, error) {
	db.mu.RLock()
	defer db.mu.RUnlock()
	a, ok := db.snap.Accounts[fmt.Sprint(id)]
	if !ok {
		return nil, ErrNotFound
	}
	cp := *a
	return &cp, nil
}

func (db *DB) ByUsername(username string) (*Account, error) {
	db.mu.RLock()
	defer db.mu.RUnlock()
	for _, a := range db.snap.Accounts {
		if strings.EqualFold(a.Username, username) {
			cp := *a
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

// Update 以函数方式改账号，避免调用方拿到内部指针。
func (db *DB) Update(id int64, fn func(*Account) error) (*Account, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	a, ok := db.snap.Accounts[fmt.Sprint(id)]
	if !ok {
		return nil, ErrNotFound
	}
	if err := fn(a); err != nil {
		return nil, err
	}
	db.markDirtyLocked()
	cp := *a
	return &cp, nil
}

func (db *DB) Delete(id int64) error {
	db.mu.Lock()
	defer db.mu.Unlock()
	k := fmt.Sprint(id)
	if _, ok := db.snap.Accounts[k]; !ok {
		return ErrNotFound
	}
	delete(db.snap.Accounts, k)
	db.markDirtyLocked()
	return nil
}

// List 返回按 ID 升序的账号副本。
func (db *DB) List() []*Account {
	db.mu.RLock()
	defer db.mu.RUnlock()
	out := make([]*Account, 0, len(db.snap.Accounts))
	for _, a := range db.snap.Accounts {
		cp := *a
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (db *DB) Count() int {
	db.mu.RLock()
	defer db.mu.RUnlock()
	return len(db.snap.Accounts)
}

// MetaGet / MetaSet 用于存全局键值（如最后活动周期、公告版本）。
func (db *DB) MetaGet(key string) (any, bool) {
	db.mu.RLock()
	defer db.mu.RUnlock()
	v, ok := db.snap.Meta[key]
	return v, ok
}

func (db *DB) MetaSet(key string, value any) {
	db.mu.Lock()
	db.snap.Meta[key] = value
	db.markDirtyLocked()
	db.mu.Unlock()
}

// Flush 仅在脏标记为真时落盘，供定时器调用。
func (db *DB) Flush() error {
	db.mu.Lock()
	dirty := db.snap.Dirty
	db.mu.Unlock()
	if !dirty {
		return nil
	}
	return db.Save()
}
