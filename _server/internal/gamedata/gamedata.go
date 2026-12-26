// Package gamedata 提供 ID 检索：把抓包得到的静态表（物品/武器/箱子/货币/工坊）
// 压成一份扁平索引，供 GM 后台检索。
//
// 索引由 tools/scripts/build_gamedata.py 生成到 gamedata/index.json。
package gamedata

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// Entry 是一条可检索的 ID。
type Entry struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"` // item / weapon / crate / currency / workshop
	NameZh   string `json:"zh,omitempty"`
	NameEn   string `json:"en,omitempty"`
	Quality  int    `json:"q,omitempty"`
	QualityN string `json:"qn,omitempty"`
	Category string `json:"cat,omitempty"`
	Original string `json:"orig,omitempty"`
	GCoin    any    `json:"gcoin,omitempty"`
}

// Index 是全部 ID 的内存索引。
type Index struct {
	mu      sync.RWMutex
	dir     string
	entries []Entry
	loaded  bool
	err     error
	kinds   map[string]int
	named   int
	byID    map[string]int // id → entries 下标（Lookup 用）
}

// New 创建一个惰性加载的索引（第一次查询时才读文件，避免拖慢启动）。
func New(dir string) *Index {
	return &Index{dir: dir, kinds: map[string]int{}}
}

// Dir 返回索引目录。
func (x *Index) Dir() string { return x.dir }

func (x *Index) ensure() error {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.loaded {
		return x.err
	}
	x.loaded = true
	p := filepath.Join(x.dir, "index.json")
	raw, err := os.ReadFile(p)
	if err != nil {
		x.err = fmt.Errorf("读取 ID 索引 %s: %w", p, err)
		return x.err
	}
	if err := json.Unmarshal(raw, &x.entries); err != nil {
		x.err = fmt.Errorf("解析 ID 索引: %w", err)
		return x.err
	}
	x.byID = make(map[string]int, len(x.entries))
	for i, e := range x.entries {
		x.kinds[e.Kind]++
		if e.NameZh != "" {
			x.named++
		}
		if _, dup := x.byID[e.ID]; !dup {
			x.byID[e.ID] = i
		}
	}
	return nil
}

// Lookup 按 ID 精确取一条记录（O(1)）。
func (x *Index) Lookup(id string) (Entry, bool) {
	if err := x.ensure(); err != nil {
		return Entry{}, false
	}
	if id == "" {
		return Entry{}, false
	}
	x.mu.RLock()
	defer x.mu.RUnlock()
	if x.byID == nil {
		return Entry{}, false
	}
	i, ok := x.byID[id]
	if !ok || i < 0 || i >= len(x.entries) {
		return Entry{}, false
	}
	return x.entries[i], true
}

// Stats 返回统计信息。
func (x *Index) Stats() map[string]any {
	err := x.ensure()
	out := map[string]any{
		"dir":   x.dir,
		"total": len(x.entries),
		"named": x.named,
		"kinds": x.kinds,
	}
	if err != nil {
		out["error"] = err.Error()
	}
	return out
}

// Query 是检索条件。
type Query struct {
	Text  string // 关键词：ID 片段或名字
	Kind  string // 限定类型，空表示全部
	Limit int
	Page  int // 从 0 开始
}

// Query 执行检索，返回当前页与总数。
func (x *Index) Query(q Query) ([]Entry, int) {
	if err := x.ensure(); err != nil {
		return nil, 0
	}
	if q.Limit <= 0 {
		q.Limit = 100
	}
	if q.Limit > 500 {
		q.Limit = 500
	}
	if q.Page < 0 {
		q.Page = 0
	}
	text := strings.ToLower(strings.TrimSpace(q.Text))
	kind := strings.ToLower(strings.TrimSpace(q.Kind))

	// 相关性优先：ID 精确 > ID 前缀 > 名字前缀 > 名字包含 > 其它，其次按 ID 排序
	type scored struct {
		e Entry
		s int
	}
	hit := make([]scored, 0, 64)
	for _, e := range x.entries {
		if kind != "" && e.Kind != kind {
			continue
		}
		s := 0
		if text != "" {
			s = score(e, text)
			if s == 0 {
				continue
			}
		}
		hit = append(hit, scored{e, s})
	}
	sort.SliceStable(hit, func(i, j int) bool {
		if hit[i].s != hit[j].s {
			return hit[i].s > hit[j].s
		}
		return hit[i].e.ID < hit[j].e.ID
	})
	total := len(hit)
	start := q.Page * q.Limit
	if start >= total {
		return []Entry{}, total
	}
	end := start + q.Limit
	if end > total {
		end = total
	}
	out := make([]Entry, 0, end-start)
	for _, h := range hit[start:end] {
		out = append(out, h.e)
	}
	return out, total
}

// score 给一条记录打分：0 表示不匹配。
func score(e Entry, text string) int {
	id := strings.ToLower(e.ID)
	switch {
	case id == text:
		return 5
	case strings.HasPrefix(id, text):
		return 4
	}
	if n := strings.ToLower(e.NameZh); n != "" {
		switch {
		case n == text:
			return 4
		case strings.HasPrefix(n, text):
			return 3
		case strings.Contains(n, text):
			return 2
		}
	}
	if n := strings.ToLower(e.NameEn); n != "" {
		switch {
		case strings.HasPrefix(n, text):
			return 3
		case strings.Contains(n, text):
			return 2
		}
	}
	if strings.Contains(id, text) {
		return 1
	}
	if e.Category != "" && strings.Contains(strings.ToLower(e.Category), text) {
		return 1
	}
	return 0
}
