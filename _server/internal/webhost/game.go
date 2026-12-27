package webhost

// game.go 是「大厅动态数据层」：把玩家存档（player.Store）与静态表（卡池/ID 索引）
// 接进前端的 UserProxyApi 调用。
//
// 覆盖范围（第一版内测 1.0）：
//
//	背包      GetInventory / EquipItem / UnequipItem / ChangeEquipSlot / ChangeCharacterEquips /
//	          SetActionSlots / LockItem / EquipItemAttachment / UnequipItemAttachment /
//	          EquipVehicleItem / UnequipVehicleItem / EquipChromaSkin / UnequipChromaSkin
//	卡池      OpenCrate / OpenCratesMany / SellItem（+ 卡池概率表来自 crate 包）
//	匹配      RequestMatch / CancelMatch / PartyUserApi@RequestReady / ChangePartyMatchingTicket /
//	          GetUserMatchingInfo / GetClientPingServers（状态机在 match.go）
//
// 信封约定（实测自 main.js）：
//   - 带 "2" 后缀的方法（equipItem2 / openCrate2 / sellItem2 ...）前端解 {Result, Error}，Error 非空就抛；
//   - getInventory / getOpenGameInfo 返回裸对象；
//   - 带 waitForPush 的调用要靠推送帧（CorrelationId 相同）把结果交给前端。

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"sort"
	"strconv"
	"strings"
	"time"

	"repubg.local/server/internal/crate"
	"repubg.local/server/internal/player"
)

// ---------- 初始存档 ----------

// starterItems 是新存档的初始物品（4 件初始外观 + 1 个卡池箱子）。
var starterItems = []string{
	"itemdesc.1708003",  // TORSO
	"itemdesc.1708011",  // LEGS
	"itemdesc.11030003", // FEET
	"itemdesc.11060013", // HEAD
	"itemdesc.14000029", // 卡池箱子（GetCategorizedCrateSummaryData 里的 42 档箱）
}

// starterCurrencies 本地内测初始货币（YG 2026-12-26 定：BP 100 万 + G-Coin 100 万）。
// seed() 按「最小值补齐」处理：低于此数就抬上来，高于此数不动（方便 GM 直接加币测试）。
var starterCurrencies = map[string]int64{
	"currencydesc.bp":       1000000,
	"currencydesc.gcoin":    1000000,
	"currencydesc.scrap":    120000,
	"currencydesc.polymers": 40000,
	// 图纸：升阶（ProgressItem）每级要 2~6 张，缺了前端 isUpgradableCurrency 直接判假 → 不出「升阶」按钮。
	"currencydesc.schematics": 50,
}

// seed 给一份新存档补齐初始物品与货币（幂等，靠 Extras["seeded"] 标记）。
func (h *host) seed(sv *player.Save) {
	if sv.Extras == nil {
		sv.Extras = map[string]any{}
	}
	if sv.Currencies == nil {
		sv.Currencies = map[string]int64{}
	}
	// 初始货币只在「首次 seed」时发放一次（见下）。之前放在 seeded 判断之前，
	// 导致每次 updateSave 都把余额抬回 100 万 → 抽卡/商店花钱后被立刻补满，
	// 用户看到「扣费没有生效」。现在已 seed 的存档不再补币，花多少扣多少。
	if v, _ := sv.Extras["seeded"].(bool); v {
		// 每次读写都在内存里做一次背包去重（同一 ItemID 的重复 count=1 栈只留一条），
		// 修「GM 全皮肤/重复开箱 → 武器列表与异色槽位翻倍」；下一次 updateSave 自然落盘。
		sv.DedupeInventory()
		return
	}
	for k, n := range starterCurrencies {
		if sv.Currencies[k] < n {
			sv.Currencies[k] = n
		}
	}
	// 初始外观直接穿上（大厅 3D 角色与 PartyDataViewChanged.EquipItemDatas 都读这里）。
	// 先放默认脸/发型/妆容（有 SkinDescId 才会走正常大厅而不是创建角色页）。
	var starterEquips []player.Equip
	for _, sid := range []string{"skindesc.male.face.01.01", "skindesc.male.hair.01.01", "skindesc.male.makeup.01.01"} {
		if d, ok := skinDescByID(sid); ok {
			eq := player.Equip{PartDescId: "partdesc." + d.SkinPart, SkinDescId: d.Id, PresetId: d.PresetId}
			if b, ok := d.BodyPresetId.(string); ok {
				eq.BodyPresetId = b
			}
			starterEquips = append(starterEquips, eq)
		}
	}
	for _, id := range starterItems {
		it := sv.AddItem(id, 1, "starter")
		part := h.partOf(id)
		if part == "partdesc.torso" || part == "partdesc.legs" || part == "partdesc.feet" || part == "partdesc.head" {
			starterEquips = append(starterEquips, player.Equip{PartDescId: part, ItemStackId: it.StackID, ItemDescId: id})
		}
	}
	if sv.Equips == nil {
		sv.Equips = map[string][]player.Equip{}
	}
	if len(sv.Equips["0"]) == 0 && len(starterEquips) > 0 {
		sv.Equips["0"] = starterEquips
	}
	sv.Extras["seeded"] = true
	sv.Extras["seededAt"] = time.Now().Format(time.RFC3339)
}

func (h *host) saveForRead() (*player.Save, error) {
	if h.players == nil {
		return nil, errors.New("玩家存档未接入")
	}
	sv, err := h.players.Load(h.accountID, h.nickname)
	if err != nil {
		return nil, err
	}
	// 首次读取时把初始物品与货币落盘（否则只改内存，下次读又按旧盘重算）。
	if v, _ := sv.Extras["seeded"].(bool); !v {
		return h.updateSave(func(*player.Save) error { return nil })
	}
	// 旧存档的货币没到初始额度（改了 starterCurrencies）→ 走一次 updateSave 把补齐后的数值落盘。
	if needsCurrencyTopUp(sv) {
		return h.updateSave(func(*player.Save) error { return nil })
	}
	h.seed(sv)
	return sv, nil
}

// needsCurrencyTopUp 判断存档里的初始货币是否低于 starterCurrencies 的下限。
// 已 seed 的存档不再补币（补币会把刚花掉的 G-Coin 抬回 100 万，等同「扣费无效」）。
func needsCurrencyTopUp(sv *player.Save) bool {
	if v, _ := sv.Extras["seeded"].(bool); v {
		return false
	}
	for k, n := range starterCurrencies {
		if sv.Currencies[k] < n {
			return true
		}
	}
	return false
}

func (h *host) updateSave(fn func(sv *player.Save) error) (*player.Save, error) {
	if h.players == nil {
		return nil, errors.New("玩家存档未接入")
	}
	return h.players.Update(h.accountID, h.nickname, func(sv *player.Save) error {
		h.seed(sv)
		return fn(sv)
	})
}

// ---------- 参数与序列化小工具 ----------

// shortName 取方法名的最后一段（小写）：inventory@InventoryUserApi@GetInventory → getinventory。
func shortName(method string) string {
	m := strings.ToLower(method)
	if i := strings.LastIndex(m, "@"); i >= 0 {
		m = m[i+1:]
	}
	return m
}

func rawArg(args []json.RawMessage, i int) json.RawMessage {
	if i < 0 || i >= len(args) {
		return nil
	}
	return args[i]
}

// argText 取字符串或数字的文本形式（stackId / itemdesc 都是字符串，但也容忍数字）。
func argText(args []json.RawMessage, i int) string {
	raw := rawArg(args, i)
	if raw == nil {
		return ""
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	if raw[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return s
		}
		return ""
	}
	return string(raw)
}

func argInt(args []json.RawMessage, i int) int {
	raw := rawArg(args, i)
	if raw == nil {
		return 0
	}
	var f float64
	if json.Unmarshal(raw, &f) == nil {
		return int(f)
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
			return n
		}
	}
	return 0
}

func argBool(args []json.RawMessage, i int) bool {
	raw := rawArg(args, i)
	if raw == nil {
		return false
	}
	var b bool
	if json.Unmarshal(raw, &b) == nil {
		return b
	}
	return strings.EqualFold(strings.Trim(string(bytes.TrimSpace(raw)), `"`), "true")
}

// argStrings 取字符串数组参数（如 setActionSlots 的 itemDesc 列表）。
func argStrings(args []json.RawMessage, i int) []string {
	raw := rawArg(args, i)
	if raw == nil {
		return nil
	}
	var out []string
	if json.Unmarshal(raw, &out) == nil {
		return out
	}
	return nil
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage(`null`)
	}
	return b
}

// envOKPayload 返回 {Result:<payload>, Error:null}。
func envOKPayload(payload any) json.RawMessage {
	return json.RawMessage(`{"Result":` + string(mustJSON(payload)) + `,"Error":null}`)
}

// envErrPayload 返回 {Result:null, Error:{Code, Message}}。
func envErrPayload(code, msg string) json.RawMessage {
	b := mustJSON(map[string]any{"Code": code, "Message": msg})
	return json.RawMessage(`{"Result":null,"Error":` + string(b) + `}`)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// ---------- 背包→前端载荷 ----------

// itemJSON 把存档里的物品转成前端 ItemStack 形状。
//
// 前端 toLegacyItem（main.js 模块 25494 QJ）会把静态表字段与堆叠字段合并，
// 这里只给堆叠必需的几个键，其余由静态表补。
func itemJSON(it player.Item) map[string]any {
	return map[string]any{
		"ItemStackId":          it.StackID,
		"ItemDescId":           it.ItemID,
		"Count":                it.Count,
		"IsLocked":             it.Locked,
		"CreatedAt":            it.CreatedAt,
		"ItemState":            map[string]any{"KillStat": false, "HeadshotStat": false},
		"EquippedVehicleParts": []any{},
		"TimeLimit":            nil,
	}
}

// equipsPayload 把存档的 Equips 转成前端 Meta.Equips（预设索引 → 装备条目数组）。
func equipsPayload(sv *player.Save) map[string]any {
	out := make(map[string]any, len(sv.Equips)+1)
	for _, k := range sortedKeys(sv.Equips) {
		entries := sv.Equips[k]
		list := make([]map[string]any, 0, len(entries))
		for _, eq := range entries {
			m := map[string]any{
				"PartDescId":  eq.PartDescId,
				"ItemStackId": eq.ItemStackId,
				"ItemDescId":  eq.ItemDescId,
			}
			if isSkinEquip(eq) {
				m["ItemDescId"] = nil
				m["SkinDescId"] = eq.SkinDescId
				m["PresetId"] = eq.PresetId
				m["BodyPresetId"] = eq.BodyPresetId
			}
			list = append(list, m)
		}
		out[k] = list
	}
	if _, ok := out["0"]; !ok {
		out["0"] = []map[string]any{}
	}
	return out
}

// invPayload 构造 GetInventory / InventoryInitialized 的 inventoryData。
func (h *host) invPayload(sv *player.Save) map[string]any {
	items := make([]map[string]any, 0, len(sv.Inventory))
	seenItem := make(map[string]bool, len(sv.Inventory))
	for _, it := range sv.Inventory {
		// 同一 ItemDescId 只下发第一条 stack（GM 批量发物会在存档里留下多份同物品，
		// FE 仓库/藏匿处武器页按 stack 逐条渲染 → 同一把武器出现 6 张卡）。
		if seenItem[it.ItemID] {
			continue
		}
		seenItem[it.ItemID] = true
		items = append(items, itemJSON(it))
	}
	currencies := make([]map[string]any, 0, len(sv.Currencies))
	for _, k := range sortedKeys(sv.Currencies) {
		// G-Coin 不走背包货币列表（静态货币表里没有它），单独由 GetGCoinExpirationInfo 下发。
		if k == "currencydesc.gcoin" {
			continue
		}
		if sv.Currencies[k] > 0 {
			currencies = append(currencies, map[string]any{"CurrencyDescId": k, "Count": sv.Currencies[k]})
		}
	}
	slots := sv.ActionSlots
	if slots == nil {
		slots = []string{}
	}
	meta := map[string]any{
		"PresetSlotIdx": sv.PresetSlotIdx,
		"Equips":        equipsPayload(sv),
		"Attachments":   []any{},
		"ActionSlots":   slots,
	}
	return map[string]any{
		"Items":                 items,
		"Currencies":            currencies,
		"WorkshopItems":         []any{},
		"Meta":                  meta,
		"NewItemStackIds":       []string{},
		"PresetSlotNotiMarkers": []any{},
		"ContenderNotiMarkers":  []any{},
	}
}

func (h *host) emptyInvPayload() map[string]any {
	return map[string]any{
		"Items":                 []any{},
		"Currencies":            []any{},
		"WorkshopItems":         []any{},
		"Meta":                  map[string]any{"PresetSlotIdx": 0, "Equips": map[string]any{"0": []any{}}, "Attachments": []any{}, "ActionSlots": []string{}},
		"NewItemStackIds":       []string{},
		"PresetSlotNotiMarkers": []any{},
		"ContenderNotiMarkers":  []any{},
	}
}

// partOf 取物品的装备部位（partdesc.torso 等）；来自 ID 索引的 cat 字段。
func (h *host) partOf(itemDescID string) string {
	if h.gamedata != nil {
		if e, ok := h.gamedata.Lookup(itemDescID); ok && e.Category != "" {
			return e.Category
		}
	}
	return ""
}

// The client merges G-Coin buckets by expiration key rather than replacing
// the map. The offline wallet is a single bucket, including at zero balance.
const localGCoinBucket = "2099-01-01T00:00:00Z"

func (h *host) gcoinInfoPayload() map[string]any {
	sv, err := h.saveForRead()
	if err != nil {
		return map[string]any{}
	}
	n := sv.Currencies["currencydesc.gcoin"]
	return map[string]any{
		localGCoinBucket: map[string]any{"Paid": n, "Free": 0, "Total": n},
	}
}

// ---------- 动态分发 ----------

// dynamicResult 处理所有带玩家状态的 RPC；未命中返回 nil，由 resultFor 落到静态骨架。
//
// 返回的已经是最终 JSON（包含 {Result,Error} 信封与否由各分支自己决定）。
func (h *host) dynamicResult(method string, args []json.RawMessage, corr string) json.RawMessage {
	switch shortName(method) {
	case "getinventory":
		sv, err := h.saveForRead()
		if err != nil {
			h.logf("warn", "GetInventory 失败: %v", err)
			return mustJSON(h.emptyInvPayload())
		}
		return mustJSON(h.invPayload(sv))

	case "getclientpingservers":
		return json.RawMessage(`[]`)

	case "getskindesc":
		// 基础外观（脸/发型/妆容）描述表：创建角色页与外观选择都依赖它。
		// 另附竞争者（contender）整套外观（SetId 匹配），否则工坊「竞争者」页
		// updateContenderPreview 读 face.Gender 抛 TypeError（见 skin.go contenderSkinDescs）。
		return envOKPayload(append(append([]skinDesc{}, skinDescs...), h.contenderSkinDescs()...))

	case "getgcoinexpirationinfo":
		// G-Coin 余额：{"<expireAt ISO>":{"Paid":N,"Free":0,"Total":N}}；
		// 前端 mapToGcoinInfoByRow 读 Paid/Free，gcoinBalance = Σ Total（main.js 1510847 / 3037793）。
		return envOKPayload(h.gcoinInfoPayload())

	case "getemotestatics":
		// 表情/喷漆静态表：前端 customize2 路由 resolver（main.js 1305942）要求
		// inventory2.EmoteStatics.length > 0 才放行，否则点 CUSTOMIZE 一直卡在加载。
		// 未知 shape 只给一条占位静态（消费点 main.js 1962 chunk：EmoteId/IsInteractable/MaxInteractUser）。
		return json.RawMessage(`[{"EmoteId":"emote.local.pose","IsInteractable":false,"MaxInteractUser":1,"ItemDescId":"","PartDescId":"","Quality":1}]`)

	case "getstorefeatured":
		// 商店精选 banner 数组（store.go storeFeatured 说明）；FE reducer li.hX 做 [...u].sort(Order)。
		return envOKPayload(h.storeFeatured())

	case "getfeatureditems":
		// 精选销售项：selector（main.js 620103 附近）读 featuredItems.SalesItems（salesItemId 数组）。
		return envOKPayload(map[string]any{"SalesItems": h.featuredSalesIDs(12)})

	case "getlongfeatureditems":
		return envOKPayload(map[string]any{"SalesItems": h.featuredSalesIDs(24)})

	case "getsalesitemdynamicdatas":
		// 商店动态条目：与静态表按 SalesItemId 合并后才会出列表（store.go 顶部说明）。
		return envOKPayload(h.salesDynamic())

	case "getbrouserstatesbyaccountid":
		// chunk 4695 fetchOverviewTabView / main.js 3102722 fetchCareerOverview$：
		// 与 GetPlayerOverview 一起 Promise.all；数组为空会抛 "[CAREER OVERVIEW] Failed to fetch"。
		return h.opBroUserStatesByAccountID(args)

	case "getplayeroverview", "getplayeroverviewforaccountinmatch":
		// 战绩「概要」页：profileView 为 null 会显示「简介加载失败.请稍后重试.」。
		return h.opPlayerOverview(args)

	case "getusermatchinginfo":
		return envOKPayload(h.matchInfoPayload())
	case "requestmatch":
		return h.opRequestMatch(args)
	case "requestready":
		// RequestReady(bool) 同时承担开始和取消：true 开始，false 取消。
		// 不能把 false 当成再次开始，否则前端不会得到可取消的稳定状态。
		if len(args) > 0 && isJSONBool(args[0]) && string(bytes.TrimSpace(args[0])) == "false" {
			return h.opCancelMatch()
		}
		return h.opRequestMatch(args)
	case "changepartymatchingticket":
		return h.opChangeTicket(args)
	case "cancelmatch", "cancelmatchbypartyid":
		return h.opCancelMatch()

	case "getallitemprogressuserstates":
		// 渐进武器进度（升阶用）：见 itemprogress.go。
		return h.opGetAllItemProgressUserStates()
	case "progressitem":
		return h.opProgressItem(args)

	case "equipitem":
		return h.opEquip(args)
	case "unequipitem":
		return h.opUnequip(args)
	case "equipvehicleitem", "unequipvehicleitem", "equipchromaskin", "unequipchromaskin":
		// 车皮部件 / 炫彩皮肤：存档暂不建模，返回当前 Equips 让前端状态保持一致。
		sv, err := h.saveForRead()
		if err != nil {
			return envErrPayload("no_save", err.Error())
		}
		return envOKPayload(equipsPayload(sv))
	case "equipitemattachment", "unequipitemattachment":
		// 挂件（武器/载具配件）：返回空 Attachments 数组，前端按 {Attachments:Tt} 消费。
		return envOKPayload([]any{})
	case "changeequipslot":
		return h.opChangeEquipSlot(args)
	case "changeequipedcustomlobby":
		return h.opChangeEquipedCustomLobby(args)
	case "changecharacterequips":
		return h.opChangeCharacterEquips(args)
	case "setactionslots":
		return h.opSetActionSlots(args)
	case "lockitem":
		return h.opLockItem(args)

	case "opencrate":
		return h.opOpenCrate(args)
	case "opencratesmany":
		return h.opOpenCratesMany(args, corr)
	case "buyitem":
		return h.opBuyItem(args)
	case "sellitem":
		return h.opSellItem(args, corr)

	case "disassembleitems", "disassembleworkshopitem", "specialdisassembleworkshopitem",
		"repurposeworkshopitem", "redeemcreditforrepurpose", "craftunitfrompieces",
		"craftworkshopitem", "openskinvoucher", "removenotimarker", "removecontendernotimarker":
		return envOKPayload(map[string]any{})
	}
	return nil
}

// ---------- 装备 ----------

// equipArgs 取 (presetIndex, itemStackId)；兼容只传 itemStackId 的单参调用。
func equipArgs(args []json.RawMessage) (preset int, stackID string) {
	stackID = argText(args, 1)
	preset = argInt(args, 0)
	if stackID == "" {
		stackID = argText(args, 0)
		preset = 0
	}
	return preset, stackID
}

func (h *host) opEquip(args []json.RawMessage) json.RawMessage {
	preset, stackID := equipArgs(args)
	if stackID == "" {
		return envErrPayload("bad_arg", "缺少 itemStackId")
	}
	var out map[string]any
	_, err := h.updateSave(func(sv *player.Save) error {
		i := sv.FindItem(stackID)
		if i < 0 {
			return fmt.Errorf("找不到物品栈 %s", stackID)
		}
		it := sv.Inventory[i]
		part := h.partOf(it.ItemID)
		if part == "" {
			return fmt.Errorf("物品 %s 没有可装备部位", it.ItemID)
		}
		key := strconv.Itoa(preset)
		list := sv.Equips[key]
		kept := make([]player.Equip, 0, len(list)+1)
		for _, e := range list {
			if e.PartDescId != part {
				kept = append(kept, e)
			} else if e.ItemStackId != stackID {
				// 同部位换装：旧的那件清掉槽位标记
				if j := sv.FindItem(e.ItemStackId); j >= 0 {
					sv.Inventory[j].Slot = ""
				}
			}
		}
		kept = append(kept, player.Equip{PartDescId: part, ItemStackId: stackID, ItemDescId: it.ItemID})
		if sv.Equips == nil {
			sv.Equips = map[string][]player.Equip{}
		}
		sv.Equips[key] = kept
		sv.Inventory[i].Slot = part
		out = equipsPayload(sv)
		return nil
	})
	if err != nil {
		return envErrPayload("equip_failed", err.Error())
	}
	h.pushInventoryRefresh()
	return envOKPayload(out)
}

func (h *host) opUnequip(args []json.RawMessage) json.RawMessage {
	preset := argInt(args, 0)
	part := argText(args, 1)
	if part == "" {
		return envErrPayload("bad_arg", "缺少 partDescId")
	}
	var out map[string]any
	_, err := h.updateSave(func(sv *player.Save) error {
		key := strconv.Itoa(preset)
		list := sv.Equips[key]
		kept := make([]player.Equip, 0, len(list))
		for _, e := range list {
			if e.PartDescId == part {
				if j := sv.FindItem(e.ItemStackId); j >= 0 {
					sv.Inventory[j].Slot = ""
				}
				continue
			}
			kept = append(kept, e)
		}
		if sv.Equips == nil {
			sv.Equips = map[string][]player.Equip{}
		}
		sv.Equips[key] = kept
		out = equipsPayload(sv)
		return nil
	})
	if err != nil {
		return envErrPayload("unequip_failed", err.Error())
	}
	h.pushInventoryRefresh()
	return envOKPayload(out)
}

func (h *host) opChangeEquipSlot(args []json.RawMessage) json.RawMessage {
	preset := argInt(args, 0)
	_, err := h.updateSave(func(sv *player.Save) error {
		sv.PresetSlotIdx = preset
		if sv.Equips == nil {
			sv.Equips = map[string][]player.Equip{}
		}
		key := strconv.Itoa(preset)
		if _, ok := sv.Equips[key]; !ok {
			sv.Equips[key] = []player.Equip{}
		}
		return nil
	})
	if err != nil {
		return envErrPayload("preset_failed", err.Error())
	}
	return envOKPayload(map[string]any{})
}

// opChangeCharacterEquips 前端：changeCharacterEquips(presetIndex, itemStackIds[], skinData, updateCharacter)
// 返回 {Result:<Equips map>, Error}（非信封自动解，调用点自己判 Gt.Error）。
func (h *host) opChangeCharacterEquips(args []json.RawMessage) json.RawMessage {
	preset := argInt(args, 0)
	stackIDs := argStrings(args, 1)
	skinEquips := skinDataEquips(args)
	var out map[string]any
	_, err := h.updateSave(func(sv *player.Save) error {
		list := make([]player.Equip, 0, len(stackIDs)+len(skinEquips))
		// 外观（脸/发型/妆容）：来自第三个参数 skinData，无物品栈，只存 SkinDescId/预设名。
		list = append(list, skinEquips...)
		for _, sid := range stackIDs {
			i := sv.FindItem(sid)
			if i < 0 {
				continue
			}
			it := sv.Inventory[i]
			part := h.partOf(it.ItemID)
			if part == "" {
				continue
			}
			list = append(list, player.Equip{PartDescId: part, ItemStackId: sid, ItemDescId: it.ItemID})
			sv.Inventory[i].Slot = part
		}
		if sv.Equips == nil {
			sv.Equips = map[string][]player.Equip{}
		}
		sv.Equips[strconv.Itoa(preset)] = list
		sv.PresetSlotIdx = preset
		out = equipsPayload(sv)
		return nil
	})
	if err != nil {
		return envErrPayload("equip_failed", err.Error())
	}
	h.pushInventoryRefresh()
	return envOKPayload(out)
}

func (h *host) opSetActionSlots(args []json.RawMessage) json.RawMessage {
	ids := argStrings(args, 0)
	clean := make([]string, 0, len(ids))
	for _, id := range ids {
		clean = append(clean, id)
	}
	_, err := h.updateSave(func(sv *player.Save) error {
		sv.ActionSlots = clean
		return nil
	})
	if err != nil {
		return envErrPayload("action_slots_failed", err.Error())
	}
	return envOKPayload(map[string]any{})
}

func (h *host) opLockItem(args []json.RawMessage) json.RawMessage {
	stackID := argText(args, 0)
	locking := argBool(args, 1)
	if stackID == "" {
		return envErrPayload("bad_arg", "缺少 itemStackId")
	}
	_, err := h.updateSave(func(sv *player.Save) error {
		i := sv.FindItem(stackID)
		if i < 0 {
			return fmt.Errorf("找不到物品栈 %s", stackID)
		}
		sv.Inventory[i].Locked = locking
		return nil
	})
	if err != nil {
		return envErrPayload("lock_failed", err.Error())
	}
	return envOKPayload(map[string]any{})
}

// pushInventoryRefresh 通知前端全量重拉 GetInventory（服务端改过存档后调用）。
func (h *host) pushInventoryRefresh() {
	if !h.hasConn() {
		return
	}
	h.invalidate("client.inventory", "", "")
	h.markPartyPush()
}

// ---------- 卡池（开箱 / 出售） ----------

// defaultGoldRate 是 default 模式下每抽的默认出金率（线上原版金档 0.4%~1.5%，百抽无金太常见）。
const defaultGoldRate = 0.10

// rollOnce 从卡池抽一次（加锁复用 rng）。GM 设了「总抽取模式」时按模式抽（见 crate.RollWithMode）。
// 每次开箱前先按 gm-crate-mode.json 的 mtime 做一次热重载检查（外部改文件立刻生效）。
func (h *host) rollOnce(crateID string) ([]crate.Reward, error) {
	if h.crates == nil {
		return nil, errors.New("卡池概率表未载入")
	}
	h.reloadDrawModeIfChanged()
	h.rollMu.Lock()
	defer h.rollMu.Unlock()
	if h.rng == nil {
		h.rng = rand.New(rand.NewSource(time.Now().UnixNano()))
	}
	return h.crates.RollWithMode(crateID, h.drawMode, h.drawTarget, h.drawGoldRate, h.rng)
}

// DrawMode 返回 GM 当前的总抽取模式、指定物品 id 与出金率（"default", "", 0.10 表示按概率+10% 出金）。
func (h *host) DrawMode() (mode, target string, goldRate float64) {
	h.rollMu.Lock()
	defer h.rollMu.Unlock()
	return crate.NormalizeDrawMode(h.drawMode), h.drawTarget, h.drawGoldRate
}

// SetDrawMode 设置 GM 总抽取模式 + 出金率并落盘（热重载见 reloadDrawModeIfChanged）。
// specificgold 必须带 target；其余模式自动忽略 target。goldRate 超出 0..1 会被夹到边界。
func (h *host) SetDrawMode(mode, target string, goldRate float64) error {
	m := crate.NormalizeDrawMode(mode)
	target = strings.TrimSpace(target)
	if m == crate.DrawModeSpecific && target == "" {
		return errors.New("全指定金模式需要填写指定的物品 id")
	}
	if m != crate.DrawModeSpecific {
		target = ""
	}
	if goldRate < 0 {
		goldRate = 0
	}
	if goldRate > 1 {
		goldRate = 1
	}
	h.rollMu.Lock()
	h.drawMode, h.drawTarget, h.drawGoldRate = m, target, goldRate
	h.rollMu.Unlock()
	h.saveDrawMode()
	h.logf("info", "GM 总抽取模式 → %s（指定 %q，出金率 %.1f%%）", m, target, goldRate*100)
	return nil
}

// applyDrawMode 只改内存态（不写盘），供热重载使用。
func (h *host) applyDrawMode(mode, target string, goldRate float64) error {
	m := crate.NormalizeDrawMode(mode)
	target = strings.TrimSpace(target)
	if m == crate.DrawModeSpecific && target == "" {
		return errors.New("全指定金模式需要填写指定的物品 id")
	}
	if m != crate.DrawModeSpecific {
		target = ""
	}
	if goldRate < 0 {
		goldRate = 0
	}
	if goldRate > 1 {
		goldRate = 1
	}
	h.rollMu.Lock()
	h.drawMode, h.drawTarget, h.drawGoldRate = m, target, goldRate
	h.rollMu.Unlock()
	return nil
}

// grantReward 把一次抽奖结果写进存档：itemdesc → 物品，currencydesc → 货币。
func (h *host) grantReward(sv *player.Save, rw crate.Reward) (player.Item, bool, string, int64) {
	amount := int64(rw.Amount)
	if amount <= 0 {
		amount = 1
	}
	switch {
	case strings.HasPrefix(rw.ID, "currencydesc."):
		if sv.Currencies == nil {
			sv.Currencies = map[string]int64{}
		}
		sv.Currencies[rw.ID] += amount
		return player.Item{}, false, rw.ID, amount
	case strings.HasPrefix(rw.ID, "workshopitemdesc."):
		// 工坊物品：第一版当普通物品入包（静态表里有 workshop 条目）
		it := sv.AddItem(rw.ID, int(amount), "crate")
		return it, true, "", 0
	default:
		it := sv.AddItem(rw.ID, int(amount), "crate")
		return it, true, "", 0
	}
}

// opOpenCrate 单开：inventory@InventoryUserApi@OpenCrate(itemStackId)
// 返回 {Result:{NewItems, NewWorkshopItems, CurrencyChanged}}，前端直接进 openCrateReceivedRewards。
func (h *host) opOpenCrate(args []json.RawMessage) json.RawMessage {
	stackID := argText(args, 0)
	if stackID == "" {
		return envErrPayload("bad_arg", "缺少 itemStackId")
	}
	newItems := make([]map[string]any, 0, 4)
	currencyChanged := map[string]int64{}
	_, err := h.updateSave(func(sv *player.Save) error {
		i := sv.FindItem(stackID)
		if i < 0 {
			return fmt.Errorf("找不到物品栈 %s", stackID)
		}
		crateID := sv.Inventory[i].ItemID
		if h.crates == nil || !h.crates.IsCrateItem(crateID) {
			return fmt.Errorf("物品 %s 不是卡池箱子", crateID)
		}
		sv.RemoveItem(stackID, 1)
		rewards, err := h.rollOnce(crateID)
		if err != nil {
			return err
		}
		for _, rw := range rewards {
			it, isItem, curID, n := h.grantReward(sv, rw)
			if isItem {
				newItems = append(newItems, itemJSON(it))
			} else {
				currencyChanged[curID] += n
			}
		}
		return nil
	})
	if err != nil {
		h.logf("warn", "OpenCrate 失败: %v", err)
		return envErrPayload("open_crate_failed", err.Error())
	}
	h.logf("info", "开箱 %s 单开 → 物品 %d 件，货币 %v", stackID, len(newItems), currencyChanged)
	h.pushInventoryRefresh()
	return envOKPayload(map[string]any{
		"NewItems":         newItems,
		"NewWorkshopItems": []any{},
		"CurrencyChanged":  currencyChanged,
	})
}

// opOpenCratesMany 多开：inventory@InventoryUserApi@OpenCratesMany({ItemStackId,Count})
// 带 waitForPush 时：先推 OpenCratesManyActionFinished（同 CorrelationId），再回 ack。
func (h *host) opOpenCratesMany(args []json.RawMessage, corr string) json.RawMessage {
	stackID := ""
	count := 0
	if raw := rawArg(args, 0); raw != nil {
		var p struct {
			ItemStackId string `json:"ItemStackId"`
			Count       int    `json:"Count"`
		}
		if json.Unmarshal(raw, &p) == nil {
			stackID = p.ItemStackId
			count = p.Count
		} else {
			// 兼容 (itemStackId, count) 两个位置参数
			stackID = argText(args, 0)
			count = argInt(args, 1)
		}
	}
	if stackID == "" {
		return envErrPayload("bad_arg", "缺少 ItemStackId")
	}
	if count <= 0 {
		count = 1
	}
	if count > 200 {
		count = 200
	}

	cards := make([]map[string]any, 0, count)
	removed := []string{}
	opened := 0
	_, err := h.updateSave(func(sv *player.Save) error {
		i := sv.FindItem(stackID)
		if i < 0 {
			return fmt.Errorf("找不到物品栈 %s", stackID)
		}
		crateID := sv.Inventory[i].ItemID
		if h.crates == nil || !h.crates.IsCrateItem(crateID) {
			return fmt.Errorf("物品 %s 不是卡池箱子", crateID)
		}
		if sv.Inventory[i].Count < count {
			return fmt.Errorf("箱子数量不足：持有 %d，请求 %d", sv.Inventory[i].Count, count)
		}
		if sv.Inventory[i].Count == count {
			removed = append(removed, stackID)
		}
		sv.RemoveItem(stackID, count)
		for n := 0; n < count; n++ {
			rewards, err := h.rollOnce(crateID)
			if err != nil {
				return err
			}
			card := map[string]any{
				"CrateId":     crateID,
				"Grade":       0,
				"IsBonus":     false,
				"IsCelebrate": false,
			}
			for _, rw := range rewards {
				it, isItem, curID, amount := h.grantReward(sv, rw)
				if isItem {
					card["AddedItem"] = itemJSON(it)
				} else {
					card["AddedCurrency"] = map[string]any{"CurrencyDescId": curID, "Count": amount}
				}
			}
			cards = append(cards, card)
			opened++
		}
		return nil
	})
	if err != nil {
		h.logf("warn", "OpenCratesMany 失败: %v", err)
		return envErrPayload("open_crates_failed", err.Error())
	}
	h.logf("info", "开箱 %s ×%d → %d 张结果卡（移除栈 %v）", stackID, count, opened, removed)

	// 带 waitForPush 的调用：推送帧必须带同一个 CorrelationId。
	if corr != "" {
		h.push("OpenCratesManyActionFinished", corr, cards, []any{}, removed)
	}
	h.pushInventoryRefresh()
	return envOKPayload(map[string]any{"crateOpenResultCards": cards})
}

// contrabandCardGrade controls presentation only, not the crate roll.
func contrabandCardGrade(quality int, reward crate.Reward) int {
	// Some archived pool entries do not have a corresponding item static row.
	if quality == 0 {
		switch strings.ToLower(strings.TrimSpace(reward.Quality)) {
		case "legendary", "mythic", "ultimate":
			quality = 9
		case "epic":
			quality = 8
		case "elite":
			quality = 7
		}
	}
	switch {
	case quality >= 9:
		return 40 // Prism enum; the contraband overlay renders this tier red.
	case quality == 8:
		return 30 // Gold (epic).
	case quality == 7:
		return 20 // Silver (elite).
	default:
		return 10 // Bronze.
	}
}

// opBuyItem 购买销售项：merchandiser@MerchandiserUserApi@BuyItem(SalesItemId, currencyId, amount)
//
// 藏匿处（contraband）的销售项 Product 就是卡池箱子 ItemDescId：购买即开箱。
// 成功后推 PaymentTransactionFinished（params 只有 result 一个字段，
// FE 枚举 _Ci（main.js 4513870）里 Success=0（不是 200！200 会走 default 分支弹购买失败框），
// FE 读 result.ResultCode===0 后走 result.Contraband.Cards → 跳 contrabandresult 页）。
func (h *host) opBuyItem(args []json.RawMessage) json.RawMessage {
	salesID := argText(args, 0)
	currency := strings.ToLower(strings.TrimSpace(argText(args, 1)))
	amount := argInt(args, 2)
	if salesID == "" {
		return envErrPayload("bad_arg", "缺少 SalesItemId")
	}
	if amount <= 0 {
		amount = 1
	}
	switch currency {
	case "", "gcoin", "currencydesc.gcoin":
	default:
		return envErrPayload("buy_item_failed", "暂不支持的货币 "+currency)
	}
	row, ok := h.salesStaticByID(salesID)
	if !ok {
		return envErrPayload("buy_item_failed", "未知的销售项 "+salesID)
	}
	if row.ProductAmount < 1 || amount > 500/row.ProductAmount {
		return envErrPayload("buy_item_failed", "购买数量超出上限")
	}
	total := row.ProductAmount * amount
	if !row.hasFeature("contraband") {
		return h.buyStoreProduct(row, total)
	}
	price := row.unitPrice() * total
	cards := make([]map[string]any, 0, total)
	_, err := h.updateSave(func(sv *player.Save) error {
		if _, err := debitGCoin(sv, price); err != nil {
			return err
		}
		for n := 0; n < total; n++ {
			rewards, err := h.rollOnce(row.ItemDescId)
			if err != nil {
				return err
			}
			card := map[string]any{
				"CrateId":     row.ItemDescId,
				"Grade":       10, // 默认铜卡（FE 枚举 QWR：NotApplicable 0 / Bronze 10 / Silver 20 / Gold 30 / Prism 40）
				"IsBonus":     false,
				"IsCelebrate": false,
			}
			bestGrade := 0
			gotItem := false
			for _, rw := range rewards {
				// 首抽判定要在 grantReward 之前看：背包里还没有这件 → 首获 → IsCelebrate（出金/首次动画）。
				firstTime := true
				for _, owned := range sv.Inventory {
					if owned.ItemID == rw.ID {
						firstTime = false
						break
					}
				}
				it, isItem, curID, amt := h.grantReward(sv, rw)
				if isItem {
					// 一张卡只有 AddedItem + AddedCurrency 两个槽：优先留品质最高的物品。
					st := h.itemStaticOf(rw.ID)
					g := contrabandCardGrade(st.Quality, rw)
					if !gotItem || g > bestGrade {
						card["AddedItem"] = itemJSON(it)
						gotItem = true
					}
					if firstTime && st.Progress != nil {
						card["IsCelebrate"] = true
					}
					if g > bestGrade {
						bestGrade = g
					}
				} else {
					// FE getReceivedCards 会丢掉只有 scrap 的卡（scrap 单独累计），
					// 只放 scraps 的话十连 10 抽只剩 8 格。所以非 scrap 货币优先占 AddedCurrency 槽。
					if curID != "currencydesc.scrap" || card["AddedCurrency"] == nil {
						card["AddedCurrency"] = map[string]any{"CurrencyDescId": curID, "Count": amt}
					}
				}
			}
			if bestGrade > 0 {
				card["Grade"] = bestGrade
			}
			cards = append(cards, card)
		}
		return nil
	})
	if err != nil {
		h.logf("warn", "BuyItem %s 失败: %v", salesID, err)
		return envErrPayload("buy_item_failed", err.Error())
	}
	h.logf("info", "购买 %s（%s）×%d 花费 %d G-Coin → %d 张结果卡", salesID, row.ItemDescId, total, price, len(cards))
	// 注意：void call 的位置参数必须与 FE 的 Ec 表一致（PaymentTransactionFinished:["result"]），
	// 也就是把 result 对象本身作为唯一参数传进去，不能再包一层 {"result": ...}。
	h.push("PaymentTransactionFinished", "", map[string]any{
		"ResultCode": 0,
		"Contraband": map[string]any{"Cards": cards},
	})
	return h.finishPurchase()
}

func debitGCoin(sv *player.Save, price int) (int64, error) {
	bal := sv.Currencies["currencydesc.gcoin"]
	if bal < int64(price) {
		return bal, fmt.Errorf("G-Coin 不足：持有 %d，需要 %d", bal, price)
	}
	sv.Currencies["currencydesc.gcoin"] = bal - int64(price)
	return bal, nil
}

func (h *host) finishPurchase() json.RawMessage {
	h.push("GCoinBalanceUpdated", "", fmt.Sprintf("pay-%d", time.Now().UnixNano()), h.gcoinInfoPayload(), "Purchase")
	h.pushInventoryRefresh()
	return envOKPayload(map[string]any{"ResultCode": 0})
}

// opSellItem 出售：inventory@InventoryUserApi@SellItem(itemStackId)
// 前端读 InventoryActionEffected.result.NewCurrencies[0].Count 当卖价。
func (h *host) opSellItem(args []json.RawMessage, corr string) json.RawMessage {
	stackID := argText(args, 0)
	if stackID == "" {
		return envErrPayload("bad_arg", "缺少 itemStackId")
	}
	var price int64
	var currency string
	_, err := h.updateSave(func(sv *player.Save) error {
		i := sv.FindItem(stackID)
		if i < 0 {
			return fmt.Errorf("找不到物品栈 %s", stackID)
		}
		it := sv.Inventory[i]
		q := 1
		if h.gamedata != nil {
			if e, ok := h.gamedata.Lookup(it.ItemID); ok && e.Quality > 0 {
				q = e.Quality
			}
		}
		price = int64((q+1)*30) * int64(it.Count)
		if price <= 0 {
			price = 30
		}
		currency = "currencydesc.bp"
		sv.RemoveItem(stackID, it.Count)
		if sv.Currencies == nil {
			sv.Currencies = map[string]int64{}
		}
		sv.Currencies[currency] += price
		return nil
	})
	if err != nil {
		h.logf("warn", "SellItem 失败: %v", err)
		return envErrPayload("sell_failed", err.Error())
	}
	h.logf("info", "出售 %s → %d %s", stackID, price, currency)

	result := map[string]any{
		"ActionType":               0,
		"NewItems":                 []any{},
		"NewCurrencies":            []map[string]any{{"CurrencyDescId": currency, "Count": price}},
		"RemoveFailedItemStackIds": []any{},
	}
	if corr != "" {
		h.push("InventoryActionEffected", corr, result)
	}
	h.pushInventoryRefresh()
	return envOKPayload(result)
}

// ---------- 战绩 / 社交档案（GetPlayerOverview、GetBroUserStatesByAccountId） ----------

// accountIDsFromArg 解析 accountId 参数：FE 可能传 [[id, ...]]、[id]、id 或 "id"。
// 注意 JS 端 accountId 是 double（76561199647066448 → JSON 里写成 …450），
// 解析后一律按「与 h.accountID 的差 < 256」判断是否本人。
func accountIDsFromArg(args []json.RawMessage, i int) []int64 {
	raw := rawArg(args, i)
	if raw == nil {
		return nil
	}
	var out []int64
	var arr []json.RawMessage
	if json.Unmarshal(raw, &arr) == nil {
		for _, el := range arr {
			if v, ok := parseAccountID(el); ok {
				out = append(out, v)
			}
		}
		return out
	}
	if v, ok := parseAccountID(raw); ok {
		out = append(out, v)
	}
	return out
}

func parseAccountID(raw json.RawMessage) (int64, bool) {
	var f float64
	if json.Unmarshal(raw, &f) == nil && f != 0 {
		return int64(f), true
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64); err == nil {
			return n, true
		}
	}
	return 0, false
}

// sameAccount 处理 JS double 精度损失：FE 回传的 AccountId 与我们下发的是同一个字面量，
// 但十进制可能相差 ±2（实测 76561199647066448 → 76561199647066450）。
func (h *host) sameAccount(aid int64) bool {
	d := aid - h.accountID
	if d < 0 {
		d = -d
	}
	return d < 256
}

// opBroUserStatesByAccountID 返回 BroUserState 数组（chunk 4695 convertToProfilePlayer）。
func (h *host) opBroUserStatesByAccountID(args []json.RawMessage) json.RawMessage {
	var sv *player.Save
	if s, err := h.saveForRead(); err == nil && s != nil {
		sv = s
	} else {
		sv = &player.Save{}
	}
	ids := accountIDsFromArg(args, 0)
	if len(ids) == 0 {
		ids = []int64{h.accountID}
	}
	out := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		out = append(out, h.broUserStateJSON(sv, id, h.nickname))
	}
	return envOKPayload(out)
}

// opPlayerOverview 返回 ProfileView（PlayerCardData + 顶层 Equips）。
func (h *host) opPlayerOverview(args []json.RawMessage) json.RawMessage {
	var sv *player.Save
	if s, err := h.saveForRead(); err == nil && s != nil {
		sv = s
	} else {
		sv = &player.Save{}
	}
	aid := h.accountID
	if ids := accountIDsFromArg(args, 0); len(ids) > 0 {
		aid = ids[0]
	}
	// 非本人账号不返回本人外观（避免把本地角色当成对方）。
	var payload map[string]any
	if h.sameAccount(aid) {
		payload = h.profileViewPayload(sv, h.accountID, h.nickname)
	} else {
		payload = h.profileViewPayload(nil, aid, h.nickname)
	}
	return envOKPayload(payload)
}
