package webhost

// itemprogress.go 渐进武器（黑货市场「武器 → 升阶」）的进度层。
//
// 前端链路（main.js / chunk 3795.b3783d661728cfd2.js）：
//
//	GetAllItemProgressUserStates  → inventory2.ItemProgressUserStates
//	  - 按 ItemStackId 与背包物品 join；有 state 的物品才算「已拥有」（isOwnedWeapon = !!ProgressUserState）
//	  - isUpgradableLevel(weapon, level) = !!ProgressUserState.Level && level === Level+1
//	  - isShowUpgradeButton = isUpgradableLevel && isUpgradableCurrency（聚合物/图纸够不够）
//	  - 没 state 时页面走「未拥有」，saveSelectedChroma() 还会读 ProgressUserState.ChromaDescId 抛 null
//	ProgressItem(itemStackId, nextLevel)
//	  - 扣 ItemProgressSpec.Data[nextLevel].Requirements（Polymers / Schematics / Bp）
//	  - 回 {Result:{Equips}}；前端随后靠 InvalidateItemProgressUserStates 推送重拉进度
//
// 进度存在存档 sv.Progress["itemLevels"][itemStackId]（缺省 1 级）。

import (
	"encoding/json"
	"strconv"

	"repubg.local/server/internal/player"
)

// itemProgressSpec 是 ProgressiveWeaponDetails.ItemProgressSpec 用得到的子集。
// Data 的键是 "1".."10"（JSON 数字键只能是字符串）。
type itemProgressSpec struct {
	MaxLevel int                              `json:"MaxLevel"`
	Data     map[string]itemProgressLevelSpec `json:"Data"`
}

type itemProgressLevelSpec struct {
	Requirements struct {
		Polymers   int `json:"Polymers"`
		Schematics int `json:"Schematics"`
		Bp         int `json:"Bp"`
	} `json:"Requirements"`
}

const itemLevelsKey = "itemLevels"

// progressLevelOf 读一把渐进武器的当前档位（缺省 1；JSON 读回的数字是 float64）。
func progressLevelOf(sv *player.Save, stackID string) int {
	lv := 1
	if sv == nil || sv.Progress == nil {
		return lv
	}
	m, ok := sv.Progress[itemLevelsKey].(map[string]any)
	if !ok {
		return lv
	}
	switch v := m[stackID].(type) {
	case float64:
		if int(v) >= 1 {
			lv = int(v)
		}
	case int:
		if v >= 1 {
			lv = v
		}
	}
	return lv
}

func setProgressLevelOf(sv *player.Save, stackID string, lv int) {
	if sv.Progress == nil {
		sv.Progress = map[string]any{}
	}
	m, ok := sv.Progress[itemLevelsKey].(map[string]any)
	if !ok {
		m = map[string]any{}
		sv.Progress[itemLevelsKey] = m
	}
	m[stackID] = lv
}

// progressStateJSON 一条 ItemProgressUserState（前端字段名逐个抄自 chunk 3795 / main.js 982xxx）。
func progressStateJSON(it player.Item, level int) map[string]any {
	return map[string]any{
		"ItemStackId":   it.StackID,
		"ItemDescId":    it.ItemID,
		"Level":         level,
		"ChromaDescId":  "",
		"ChromaStackId": "",
		"ItemState":     map[string]any{"KillStat": 0, "HeadshotStat": 0},
	}
}

// progressiveStates 背包里所有渐进武器各给一条进度状态。
func (h *host) progressiveStates(sv *player.Save) []map[string]any {
	out := make([]map[string]any, 0, 160)
	seen := make(map[string]bool, 160)
	for _, it := range sv.Inventory {
		if it.StackID == "" {
			continue
		}
		st := h.itemStaticOf(it.ItemID)
		if st.Progress == nil || len(st.Progress.Data) == 0 {
			continue
		}
		// 同一把武器只出一条进度状态（按 ItemDescId 去重）：存档里同一物品可能有多个 stack
		// （GM 批量发物造成），逐 stack 出状态会让异色槽位/武器卡片重复好几份。
		if seen[it.ItemID] {
			continue
		}
		seen[it.ItemID] = true
		out = append(out, progressStateJSON(it, progressLevelOf(sv, it.StackID)))
	}
	return out
}

func (h *host) opGetAllItemProgressUserStates() json.RawMessage {
	sv, err := h.saveForRead()
	if err != nil {
		return envErrPayload("no_save", err.Error())
	}
	return envOKPayload(h.progressiveStates(sv))
}

// opProgressItem 升阶：ProgressItem(itemStackId, nextLevel)。
func (h *host) opProgressItem(args []json.RawMessage) json.RawMessage {
	stackID := argText(args, 0)
	next := argInt(args, 1)
	if stackID == "" || next <= 0 {
		return envErrPayload("bad_arg", "缺少 itemStackId / nextLevel")
	}
	var equips map[string]any
	fail := ""
	_, err := h.updateSave(func(sv *player.Save) error {
		idx := sv.FindItem(stackID)
		if idx < 0 {
			fail = "item_not_found"
			return nil
		}
		it := sv.Inventory[idx]
		spec := h.itemStaticOf(it.ItemID).Progress
		if spec == nil || len(spec.Data) == 0 {
			fail = "not_progressive"
			return nil
		}
		cur := progressLevelOf(sv, stackID)
		maxLv := spec.MaxLevel
		if maxLv <= 0 {
			maxLv = len(spec.Data)
		}
		// 允许一次跳多级（累计扣 cur+1..next 的 Requirements）；也兼容逐级调用。
		if next <= cur || next > maxLv {
			fail = "bad_level"
			return nil
		}
		var needPolymers, needSchematics, needBp int
		for lv := cur + 1; lv <= next; lv++ {
			specLv, ok := spec.Data[strconv.Itoa(lv)]
			if !ok {
				fail = "no_level_spec"
				return nil
			}
			needPolymers += specLv.Requirements.Polymers
			needSchematics += specLv.Requirements.Schematics
			needBp += specLv.Requirements.Bp
		}
		if sv.Currencies["currencydesc.polymers"] < int64(needPolymers) ||
			sv.Currencies["currencydesc.schematics"] < int64(needSchematics) ||
			(needBp > 0 && sv.Currencies["currencydesc.bp"] < int64(needBp)) {
			fail = "not_enough_currency"
			return nil
		}
		sv.Currencies["currencydesc.polymers"] -= int64(needPolymers)
		sv.Currencies["currencydesc.schematics"] -= int64(needSchematics)
		if needBp > 0 {
			sv.Currencies["currencydesc.bp"] -= int64(needBp)
		}
		setProgressLevelOf(sv, stackID, next)
		equips = equipsPayload(sv)
		return nil
	})
	if err != nil {
		return envErrPayload("save_failed", err.Error())
	}
	if fail != "" {
		return envErrPayload(fail, "升阶失败: "+fail)
	}
	h.push("InvalidateItemProgressUserStates", "")
	h.pushInventoryRefresh()
	h.logf("info", "升阶成功 %s → Lv.%d", stackID, next)
	return envOKPayload(map[string]any{"Equips": equips})
}
