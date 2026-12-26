// Package player 维护单个玩家的存档：货币、物品、邮件、进度。
//
// 存档文件落在 <storage.dir>/players/<accountId>.json，一个账号一个文件，
// 人肉可读、可直接用 GM 页面改，也方便 git diff。
package player

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"time"
)

// ErrBadID 表示账号 ID 非法（避免路径穿越）。
var ErrBadID = errors.New("非法账号 ID")

// Item 是背包里的一件物品（带 stackId，对应前端 ItemStackId）。
type Item struct {
	ItemID    string `json:"itemId"`              // itemdesc.1708001
	Count     int    `json:"count"`               // 数量（唯一物品恒为 1）
	Slot      string `json:"slot,omitempty"`      // 装备槽，空表示未装备
	Source    string `json:"source,omitempty"`    // 来源：starter / gm / crate / match
	Obtained  string `json:"obtained,omitempty"`  // 获得时间
	StackID   string `json:"stackId,omitempty"`   // 前端 ItemStackId（缺省时由 id 生成）
	Locked    bool   `json:"locked,omitempty"`    // 前端 IsLocked
	CreatedAt string `json:"createdAt,omitempty"` // 前端 CreatedAt
}

// Equip 是一次装备栏位条目（前端 Meta.Equips[presetIndex] 的元素）。
type Equip struct {
	PartDescId   string `json:"partDescId"`
	ItemStackId  string `json:"itemStackId,omitempty"`
	ItemDescId   string `json:"itemDescId,omitempty"`
	SkinDescId   string `json:"skinDescId,omitempty"`   // 外观部件（face/hair/makeup）关联的基础肤色描述 id
	PresetId     string `json:"presetId,omitempty"`     // 原生预设名（如 M_Face_01）
	BodyPresetId string `json:"bodyPresetId,omitempty"` // 原生体型预设名（如 M_NudeBody_01）
}

// Mail 是一封邮件（GM 后台发奖用）。
type Mail struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	Items     []Item    `json:"items"`
	Currency  int64     `json:"currency"` // 附带的 BP
	GCoin     int64     `json:"gcoin"`    // 附带的 G-Coin
	Sender    string    `json:"sender"`   // 发件人显示名
	CreatedAt time.Time `json:"createdAt"`
	Claimed   bool      `json:"claimed"`
	ExpireAt  time.Time `json:"expireAt"`
}

// Save 是一个玩家的完整存档。
type Save struct {
	Version       int                `json:"version"`
	AccountID     int64              `json:"accountId"`
	Nickname      string             `json:"nickname"`
	Currencies    map[string]int64   `json:"currencies"` // bp / gcoin / credit / fragment / polymer / blueprint ...
	Inventory     []Item             `json:"inventory"`
	Mailbox       []Mail             `json:"mailbox"`
	Equips        map[string][]Equip `json:"equips,omitempty"`      // 预设索引（字符串）→ 装备条目
	ActionSlots   []string           `json:"actionSlots,omitempty"` // 表情/喷漆快捷栏 itemdesc id
	PresetSlotIdx int                `json:"presetSlotIdx"`
	NextStack     int                `json:"nextStack,omitempty"` // 递增的 ItemStackId 计数器（不复用已删栈的 id）
	Progress      map[string]any     `json:"progress"`            // 通行证 / 段位 / 战绩 / 对局记录
	Extras        map[string]any     `json:"extras"`              // 预留：自定义字段
	CreatedAt     time.Time          `json:"createdAt"`
	UpdatedAt     time.Time          `json:"updatedAt"`
}

// Store 管理所有玩家存档。
type Store struct {
	mu  sync.RWMutex
	dir string
}

// Open 打开（必要时创建）存档目录。
func Open(dir string) (*Store, error) {
	if dir == "" {
		return nil, errors.New("存档目录为空")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return &Store{dir: dir}, nil
}

// Dir 返回存档目录。
func (s *Store) Dir() string { return s.dir }

// Path 返回某账号的存档路径。
func (s *Store) Path(id int64) (string, error) {
	if id <= 0 {
		return "", ErrBadID
	}
	return filepath.Join(s.dir, strconv.FormatInt(id, 10)+".json"), nil
}

// New 生成一份默认存档：空背包、货币清零、一封欢迎邮件。
func New(id int64, nickname string) *Save {
	now := time.Now()
	return &Save{
		Version:    2,
		AccountID:  id,
		Nickname:   nickname,
		Currencies: map[string]int64{},
		Inventory:  []Item{},
		Equips:     map[string][]Equip{},
		Mailbox: []Mail{{
			ID:        "welcome",
			Title:     "欢迎来到本地服务器",
			Body:      "这是 repubg 本地服务端生成的初始存档。",
			Sender:    "系统",
			CreatedAt: now,
			ExpireAt:  now.AddDate(1, 0, 0),
		}},
		Progress:  map[string]any{},
		Extras:    map[string]any{},
		CreatedAt: now,
		UpdatedAt: now,
	}
}

func (s *Store) loadUnlocked(id int64, nickname string) (*Save, error) {
	p, err := s.Path(id)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return New(id, nickname), nil
		}
		return nil, err
	}
	var sv Save
	if err := json.Unmarshal(raw, &sv); err != nil {
		return nil, fmt.Errorf("存档损坏 %s: %w", p, err)
	}
	if sv.Currencies == nil {
		sv.Currencies = map[string]int64{}
	}
	if sv.Progress == nil {
		sv.Progress = map[string]any{}
	}
	if sv.Extras == nil {
		sv.Extras = map[string]any{}
	}
	if sv.Equips == nil {
		sv.Equips = map[string][]Equip{}
	}
	if sv.Nickname == "" {
		sv.Nickname = nickname
	}
	sv.normalize()
	return &sv, nil
}

// normalize 给老存档补齐 stackId（按 1..N 赋值）与 createdAt。
func (sv *Save) normalize() {
	used := map[string]bool{}
	for _, it := range sv.Inventory {
		if it.StackID != "" {
			used[it.StackID] = true
		}
	}
	next := 1
	for i := range sv.Inventory {
		it := &sv.Inventory[i]
		if it.StackID == "" {
			for used[strconv.Itoa(next)] {
				next++
			}
			it.StackID = strconv.Itoa(next)
			used[it.StackID] = true
			next++
		}
		if it.Count <= 0 {
			it.Count = 1
		}
		if it.CreatedAt == "" {
			it.CreatedAt = sv.CreatedAt.Format(time.RFC3339)
		}
	}
}

// Load 读取存档；文件不存在时返回默认存档（不落盘）。
func (s *Store) Load(id int64, nickname string) (*Save, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.loadUnlocked(id, nickname)
}

func (s *Store) saveLocked(sv *Save) error {
	p, err := s.Path(sv.AccountID)
	if err != nil {
		return err
	}
	sv.UpdatedAt = time.Now()
	if sv.Version == 0 {
		sv.Version = 2
	}
	if sv.Currencies == nil {
		sv.Currencies = map[string]int64{}
	}
	if sv.Equips == nil {
		sv.Equips = map[string][]Equip{}
	}
	raw, err := json.MarshalIndent(sv, "", "  ")
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// Save 原子写回存档。
func (s *Store) Save(sv *Save) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveLocked(sv)
}

// Update 原子地「读 → 改 → 写」，避免并发丢写。
func (s *Store) Update(id int64, nickname string, fn func(*Save) error) (*Save, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sv, err := s.loadUnlocked(id, nickname)
	if err != nil {
		return nil, err
	}
	if err := fn(sv); err != nil {
		return nil, err
	}
	if err := s.saveLocked(sv); err != nil {
		return nil, err
	}
	return sv, nil
}

// List 列出所有已落盘的存档摘要。
func (s *Store) List() ([]SaveBrief, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, err
	}
	out := make([]SaveBrief, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		id, err := strconv.ParseInt(e.Name()[:len(e.Name())-5], 10, 64)
		if err != nil {
			continue
		}
		sv, err := s.Load(id, "")
		if err != nil {
			continue
		}
		out = append(out, SaveBrief{
			AccountID:  sv.AccountID,
			Nickname:   sv.Nickname,
			Items:      len(sv.Inventory),
			Mails:      len(sv.Mailbox),
			Currencies: sv.Currencies,
			UpdatedAt:  sv.UpdatedAt,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].AccountID < out[j].AccountID })
	return out, nil
}

// SaveBrief 是存档摘要（列表用）。
type SaveBrief struct {
	AccountID  int64            `json:"accountId"`
	Nickname   string           `json:"nickname"`
	Items      int              `json:"items"`
	Mails      int              `json:"mails"`
	Currencies map[string]int64 `json:"currencies"`
	UpdatedAt  time.Time        `json:"updatedAt"`
}

// AddMail 追加一封 GM 邮件并落盘，返回更新后的存档。
func (s *Store) AddMail(id int64, nickname string, m Mail) (*Save, error) {
	sv, err := s.Update(id, nickname, func(sv *Save) error {
		now := time.Now()
		if m.ID == "" {
			m.ID = fmt.Sprintf("mail-%d", now.UnixNano())
		}
		if m.CreatedAt.IsZero() {
			m.CreatedAt = now
		}
		if m.ExpireAt.IsZero() {
			m.ExpireAt = now.AddDate(0, 0, 30)
		}
		if m.Sender == "" {
			m.Sender = "GM"
		}
		sv.Mailbox = append([]Mail{m}, sv.Mailbox...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return sv, nil
}

// DedupeInventory 合并同一 ItemID 的重复 stack。
//
// GM 批量发物（source=gm-all）与重复开箱会在背包里留下多条 count=1 的同一件物品，前端把每条栈
// 都当成一件：渐进武器列表重复 6 份、异色槽位从 3 个变 6 个。这里保留首条、丢弃其余 count==1 的
// 重复栈，并把 Equips[].ItemStackId 与 Progress["itemLevels"] 的键重映射到保留栈（等级取最大）。
// count>1 的堆叠型消耗品不参与合并（不同堆叠是不同数量的同一物品）。
func (sv *Save) DedupeInventory() {
	if sv == nil || len(sv.Inventory) == 0 {
		return
	}
	firstIdx := make(map[string]int, len(sv.Inventory))
	remap := make(map[string]string)
	out := make([]Item, 0, len(sv.Inventory))
	for _, it := range sv.Inventory {
		if it.Count > 1 || it.ItemID == "" {
			out = append(out, it)
			continue
		}
		if idx, ok := firstIdx[it.ItemID]; ok {
			if it.StackID != "" && it.StackID != out[idx].StackID {
				remap[it.StackID] = out[idx].StackID
			}
			continue
		}
		firstIdx[it.ItemID] = len(out)
		out = append(out, it)
	}
	sv.Inventory = out
	if len(remap) == 0 {
		return
	}
	for k, list := range sv.Equips {
		for i := range list {
			if to, ok := remap[list[i].ItemStackId]; ok {
				list[i].ItemStackId = to
			}
		}
		sv.Equips[k] = list
	}
	if sv.Progress != nil {
		if m, ok := sv.Progress["itemLevels"].(map[string]any); ok {
			for from, to := range remap {
				v, has := m[from]
				if !has {
					continue
				}
				delete(m, from)
				if cur, hasCur := m[to]; hasCur && levelNum(cur) >= levelNum(v) {
					continue
				}
				m[to] = v
			}
		}
	}
}

func levelNum(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	}
	return 0
}

// NextStackID 生成一个没用过的 stackId。
func (sv *Save) NextStackID() string {
	if sv.NextStack <= 0 {
		max := 0
		for _, it := range sv.Inventory {
			if n, err := strconv.Atoi(it.StackID); err == nil && n > max {
				max = n
			}
		}
		sv.NextStack = max
	}
	sv.NextStack++
	return strconv.Itoa(sv.NextStack)
}

// FindItem 按 stackId 找物品下标，找不到返回 -1。
func (sv *Save) FindItem(stackID string) int {
	for i := range sv.Inventory {
		if sv.Inventory[i].StackID == stackID {
			return i
		}
	}
	return -1
}

// AddItem 往背包里加一件物品并返回它（不落盘）。
func (sv *Save) AddItem(descID string, count int, source string) Item {
	now := time.Now()
	if count <= 0 {
		count = 1
	}
	it := Item{
		ItemID:    descID,
		Count:     count,
		Source:    source,
		Obtained:  now.Format(time.RFC3339),
		StackID:   sv.NextStackID(),
		CreatedAt: now.Format(time.RFC3339),
	}
	sv.Inventory = append(sv.Inventory, it)
	return it
}

// RemoveItem 扣减某 stackId 的数量；数量归零则移除该条目。
func (sv *Save) RemoveItem(stackID string, n int) bool {
	i := sv.FindItem(stackID)
	if i < 0 {
		return false
	}
	if n <= 0 || sv.Inventory[i].Count <= n {
		sv.Inventory = append(sv.Inventory[:i], sv.Inventory[i+1:]...)
	} else {
		sv.Inventory[i].Count -= n
	}
	return true
}
