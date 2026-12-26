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
