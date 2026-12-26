// Package crate 加载「开箱卡池」概率表：web/api/GetCategorizedCrateSummaryDataGzipped.gz.b64。
//
// 这份数据来自官方静态接口（前端 PublicProxyApi 的 GetCategorizedCrateSummaryDataGzipped），
// 共 308 条箱子记录、129 个唯一箱 id；每条给出 Items[] 里每一档抽取结果与概率。
// 本包只做两件事：
//
//  1. 解析并缓存概率表（按箱 id 建索引）
//  2. 按概率掷骰（Roll），返回本次命中的奖励列表
//
// 掷骰规则：Items[i].Probability 是「档位概率」，同一箱所有档位概率之和 = 1.0。
// 命中某一档后，该档 ItemList 里的每个元素都发给玩家（主物品 + 附带的 scraps 等）。
package crate

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// FileName 是概率表文件名（gzip + base64 包装的 JSON 数组）。
const FileName = "GetCategorizedCrateSummaryDataGzipped.gz.b64"

// Reward 是某一档抽奖结果里的一件奖励。
type Reward struct {
	ID              string `json:"id"`         // itemdesc.x / currencydesc.x / workshopitemdesc.x
	Name            string `json:"name"`       // 显示名
	PartDescId      string `json:"partDescId"` // 部件（武器/衣服部位）
	Amount          int    `json:"amount"`     // 数量
	Quality         string `json:"quality"`    // legendary / epic / rare ...
	PreviewCategory string `json:"previewCategory"`
	IsProgressive   bool   `json:"isProgressive"`
	IsChroma        bool   `json:"isChroma"`
}

// Slot 是概率表里的一档：命中后发 ItemList 中全部内容。
type Slot struct {
	Probability float64  `json:"probability"`
	ItemList    []Reward `json:"itemList"`
}

// Crate 是一个箱子（卡池）的全部档位。
type Crate struct {
	ItemDescId  string `json:"itemDescId"`  // 箱子物品 id（itemdesc.x）
	SalesItemId string `json:"salesItemId"` // 售卖项 id
	MainItem    Slot   `json:"mainItem"`    // 主物品档（大概率指向箱子里的头奖）
	Items       []Slot `json:"items"`       // 全部档位（概率和 = 1）
}

// Table 是概率表索引。
type Table struct {
	byID  map[string]*Crate
	order []string
	total int
}

type rawSlot struct {
	ItemList []struct {
		Id              string `json:"Id"`
		Name            string `json:"Name"`
		PartDescId      string `json:"PartDescId"`
		Amount          int    `json:"Amount"`
		Quality         string `json:"Quality"`
		PreviewCategory string `json:"PreviewCategory"`
		IsProgressive   bool   `json:"IsProgressive"`
		IsChroma        bool   `json:"IsChroma"`
	} `json:"ItemList"`
	Probability float64 `json:"Probability"`
}

type rawCrate struct {
	ItemDescId  string    `json:"ItemDescId"`
	SalesItemId string    `json:"SalesItemId"`
	MainItem    rawSlot   `json:"MainItem"`
	Items       []rawSlot `json:"Items"`
}

// Load 读取 <dir>/GetCategorizedCrateSummaryDataGzipped.gz.b64。
func Load(dir string) (*Table, error) {
	p := filepath.Join(dir, FileName)
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	return Parse(raw)
}

// Parse 解析 gzip+b64 包住的 JSON 数组。
func Parse(raw []byte) (*Table, error) {
	txt := strings.TrimSpace(string(raw))
	// 去掉可能存在的 data: 前缀
	if i := strings.Index(txt, "base64,"); i >= 0 {
		txt = txt[i+len("base64,"):]
	}
	txt = strings.NewReplacer("\r", "", "\n", "", "\t", "", " ", "").Replace(txt)
	bin, err := base64.StdEncoding.DecodeString(txt)
	if err != nil {
		return nil, fmt.Errorf("base64 解码失败: %w", err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(bin))
	if err != nil {
		return nil, fmt.Errorf("gzip 解压失败: %w", err)
	}
	defer zr.Close()
	var list []rawCrate
	if err := json.NewDecoder(zr).Decode(&list); err != nil {
		return nil, fmt.Errorf("解析卡池 JSON 失败: %w", err)
	}
	t := &Table{byID: make(map[string]*Crate, len(list))}
	for _, rc := range list {
		if rc.ItemDescId == "" {
			continue
		}
		c := &Crate{ItemDescId: rc.ItemDescId, SalesItemId: rc.SalesItemId}
		c.MainItem = convSlot(rc.MainItem)
		for _, s := range rc.Items {
			c.Items = append(c.Items, convSlot(s))
		}
		// 同一 ItemDescId 会因不同批次/销售项重复出现：保留档位最全的一条
		if old, ok := t.byID[rc.ItemDescId]; !ok || len(c.Items) > len(old.Items) {
			if !ok {
				t.order = append(t.order, rc.ItemDescId)
			}
			t.byID[rc.ItemDescId] = c
		}
		t.total++
	}
	sort.Strings(t.order)
	if len(t.byID) == 0 {
		return nil, errors.New("卡池表为空")
	}
	return t, nil
}

func convSlot(s rawSlot) Slot {
	out := Slot{Probability: s.Probability}
	for _, it := range s.ItemList {
		out.ItemList = append(out.ItemList, Reward{
			ID: it.Id, Name: it.Name, PartDescId: it.PartDescId, Amount: it.Amount,
			Quality: it.Quality, PreviewCategory: it.PreviewCategory,
			IsProgressive: it.IsProgressive, IsChroma: it.IsChroma,
		})
	}
	return out
}

// Count 返回唯一箱数。
func (t *Table) Count() int {
	if t == nil {
		return 0
	}
	return len(t.byID)
}

// IDs 返回所有箱 id（排序后）。
func (t *Table) IDs() []string {
	if t == nil {
		return nil
	}
	return append([]string(nil), t.order...)
}

// Get 按箱子物品 id 取卡池。
func (t *Table) Get(itemDescID string) *Crate {
	if t == nil {
		return nil
	}
	return t.byID[itemDescID]
}

// Roll 按概率从某箱抽一次，返回命中档位的奖励列表（已拷贝）。
// 桶内用累计概率做二分；概率为 0 或为负的档位直接跳过。
func (t *Table) Roll(itemDescID string, rng *rand.Rand) ([]Reward, error) {
	c := t.Get(itemDescID)
	if c == nil {
		return nil, fmt.Errorf("未知的箱子 id: %s", itemDescID)
	}
	if len(c.Items) == 0 {
		return nil, fmt.Errorf("箱子 %s 没有抽取档位", itemDescID)
	}
	var total float64
	for _, s := range c.Items {
		if s.Probability > 0 {
			total += s.Probability
		}
	}
	if total <= 0 {
		return nil, fmt.Errorf("箱子 %s 概率表无效", itemDescID)
	}
	x := rng.Float64() * total
	var acc float64
	chosen := &c.Items[len(c.Items)-1]
	for i := range c.Items {
		p := c.Items[i].Probability
		if p <= 0 {
			continue
		}
		acc += p
		if x <= acc {
			chosen = &c.Items[i]
			break
		}
	}
	out := make([]Reward, 0, len(chosen.ItemList))
	out = append(out, chosen.ItemList...)
	return out, nil
}

// ---------- GM 抽取模式（总开关，影响所有开箱入口：GM 发箱 / 藏匿处购买 / 开箱） ----------

// 抽取模式取值（GM 页面下拉框）。
const (
	DrawModeDefault    = "default"      // 默认：按概率表掷骰
	DrawModeRandomGold = "randomgold"   // 全随机金：每次必出该池的「金」档（多档金时随机挑一档）
	DrawModeSpecific   = "specificgold" // 全指定金：每次必出指定物品 id（Target）
)

// NormalizeDrawMode 把外部输入归一化成已知模式；未知值回落 default。
func NormalizeDrawMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case DrawModeRandomGold:
		return DrawModeRandomGold
	case DrawModeSpecific:
		return DrawModeSpecific
	default:
		return DrawModeDefault
	}
}

// qualityRank 给品质排序（越稀有越大），用于「池里没有传奇/终极时退而求其次挑最高品质档」。
func qualityRank(q string) int {
	switch strings.ToLower(strings.TrimSpace(q)) {
	case "ultimate":
		return 6
	case "mythic":
		return 5
	case "legendary":
		return 4
	case "epic":
		return 3
	case "elite":
		return 2
	case "rare":
		return 1
	case "special":
		return 0
	}
	return -1
}

// IsGoldReward 判断一件奖励是不是「金」（头奖）：
// 品质 legendary / mythic / ultimate，或预览类别 PROGRESSIVE（渐进枪皮）/ CHROMA（炫彩）；
// 货币永远不算金。
func IsGoldReward(r Reward) bool {
	if r.ID == "" || strings.HasPrefix(r.ID, "currencydesc.") {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(r.Quality)) {
	case "legendary", "mythic", "ultimate":
		return true
	}
	switch strings.ToUpper(strings.TrimSpace(r.PreviewCategory)) {
	case "PROGRESSIVE", "CHROMA":
		return true
	}
	return false
}

// slotRank 取一档里所有奖励的最高品质序号（跳过货币）。
func slotRank(s Slot) int {
	best := -1
	for _, r := range s.ItemList {
		if strings.HasPrefix(r.ID, "currencydesc.") {
			continue
		}
		if rk := qualityRank(r.Quality); rk > best {
			best = rk
		}
	}
	return best
}

// GoldSlots 返回某箱的「金」档（保持档位表里的顺序）：
//  1. 含金奖励（传奇/终极/渐进/炫彩）的档位；
//  2. 池里一个金都没有时，退到品质最高的那几档；
//  3. 再没有就退回主物品档 MainItem；MainItem 也空就返回全部档位。
func (c *Crate) GoldSlots() []Slot {
	if c == nil {
		return nil
	}
	var gold []Slot
	for _, s := range c.Items {
		for _, r := range s.ItemList {
			if IsGoldReward(r) {
				gold = append(gold, s)
				break
			}
		}
	}
	if len(gold) > 0 {
		return gold
	}
	best := -1
	for _, s := range c.Items {
		if rk := slotRank(s); rk > best {
			best = rk
		}
	}
	if best >= 0 {
		for _, s := range c.Items {
			if slotRank(s) == best {
				gold = append(gold, s)
			}
		}
		if len(gold) > 0 {
			return gold
		}
	}
	if len(c.MainItem.ItemList) > 0 {
		return []Slot{c.MainItem}
	}
	return c.Items
}

// pickWeighted 在给定档位里按 Probability 权重挑一档（权重全为 0 时等概率）。
func pickWeighted(slots []Slot, rng *rand.Rand) Slot {
	if len(slots) == 1 {
		return slots[0]
	}
	var total float64
	for _, s := range slots {
		if s.Probability > 0 {
			total += s.Probability
		}
	}
	if total <= 0 {
		return slots[rng.Intn(len(slots))]
	}
	x := rng.Float64() * total
	var acc float64
	for _, s := range slots {
		if s.Probability <= 0 {
			continue
		}
		acc += s.Probability
		if x <= acc {
			return s
		}
	}
	return slots[len(slots)-1]
}

// RollWithGoldRate 默认概率模式下的「出金率提升」：
//   - goldRate<=0 或池里没有金档 → 直接走 Roll（原版概率）；
//   - 否则先掷一枚 goldRate 的硬币：命中就在金档里按原概率权重挑一档；
//     没命中就在非金档里按原概率权重挑一档（各档相对比例保持原样）。
//
// 线上原版金档总概率常在 0.4%~1.5%，百抽无金太常见；GM 侧可以用 goldRate 把每抽出金率
// 抬到合适水平（默认 0.10，即 10%），且不改动概率表文件。
func (t *Table) RollWithGoldRate(itemDescID string, goldRate float64, rng *rand.Rand) ([]Reward, error) {
	c := t.Get(itemDescID)
	if c == nil {
		return nil, fmt.Errorf("未知的箱子 id: %s", itemDescID)
	}
	if goldRate <= 0 || len(c.Items) == 0 {
		return t.Roll(itemDescID, rng)
	}
	if goldRate > 1 {
		goldRate = 1
	}
	var gold, normal []Slot
	for _, s := range c.Items {
		isGold := false
		for _, r := range s.ItemList {
			if IsGoldReward(r) {
				isGold = true
				break
			}
		}
		if isGold {
			gold = append(gold, s)
		} else {
			normal = append(normal, s)
		}
	}
	if len(gold) == 0 {
		return t.Roll(itemDescID, rng)
	}
	var chosen Slot
	switch {
	case len(normal) == 0:
		chosen = pickWeighted(gold, rng)
	case rng.Float64() < goldRate:
		chosen = pickWeighted(gold, rng)
	default:
		chosen = pickWeighted(normal, rng)
	}
	out := make([]Reward, 0, len(chosen.ItemList))
	out = append(out, chosen.ItemList...)
	return out, nil
}

// RollWithMode 按 GM 的「总抽取模式」抽一次：
//   - default    → RollWithGoldRate（goldRate<=0 时等同 Roll 原版概率）；
//   - randomgold → 在 GoldSlots() 里等概率随机挑一档；
//   - specificgold → 抽 Target 这件物品：它在本池的某档里就发那一整档；不在池里就单独发这一件（x1）。
func (t *Table) RollWithMode(itemDescID, mode, target string, goldRate float64, rng *rand.Rand) ([]Reward, error) {
	m := NormalizeDrawMode(mode)
	if m == DrawModeDefault {
		return t.RollWithGoldRate(itemDescID, goldRate, rng)
	}
	c := t.Get(itemDescID)
	if c == nil {
		return nil, fmt.Errorf("未知的箱子 id: %s", itemDescID)
	}
	if m == DrawModeRandomGold {
		slots := c.GoldSlots()
		if len(slots) == 0 {
			return t.Roll(itemDescID, rng)
		}
		s := slots[rng.Intn(len(slots))]
		out := make([]Reward, 0, len(s.ItemList))
		out = append(out, s.ItemList...)
		return out, nil
	}
	// specificgold
	target = strings.TrimSpace(target)
	if target == "" {
		return nil, errors.New("全指定金模式需要填写指定的物品 id")
	}
	for _, s := range c.Items {
		for _, r := range s.ItemList {
			if strings.EqualFold(r.ID, target) {
				out := make([]Reward, 0, len(s.ItemList))
				out = append(out, s.ItemList...)
				return out, nil
			}
		}
	}
	if len(c.MainItem.ItemList) > 0 && strings.EqualFold(c.MainItem.ItemList[0].ID, target) {
		out := make([]Reward, 0, len(c.MainItem.ItemList))
		out = append(out, c.MainItem.ItemList...)
		return out, nil
	}
	// 不在本池：直接发这一件（数量 1），方便 GM 指定任意皮肤
	return []Reward{{ID: target, Amount: 1}}, nil
}

// DropTable 返回某箱的概率表文本（给 GM 页面看）。
func (t *Table) DropTable(itemDescID string) []map[string]any {
	c := t.Get(itemDescID)
	if c == nil {
		return nil
	}
	out := make([]map[string]any, 0, len(c.Items))
	for _, s := range c.Items {
		names := make([]string, 0, len(s.ItemList))
		for _, r := range s.ItemList {
			names = append(names, fmt.Sprintf("%s x%d", r.ID, r.Amount))
		}
		out = append(out, map[string]any{
			"probability": s.Probability,
			"items":       names,
		})
	}
	return out
}

// IsCrateItem 判断某个 itemdesc 是不是概率表里的箱子。
func (t *Table) IsCrateItem(itemDescID string) bool {
	return t.Get(itemDescID) != nil
}
