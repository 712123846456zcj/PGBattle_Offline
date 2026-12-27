package webhost

// store.go 商店动态数据层。
//
// 前端的商店列表不是直接读静态表：main.js 630000 区（模块 30398）的合并选择器
//
//	A = combine(store.salesItemStaticItems, dynamicById, ...) =>
//	    若 dynamicById 为空直接返回 []（整页空白），否则逐条 { ...静态条目, ...动态条目 }
//
// 也就是说：
//   - 静态条目来自 HTTP 样本 web/api/GetSalesItemStaticDatas.json（含 Product.ItemViewData.ItemDescId）
//   - 动态条目来自 WS 方法 GetSalesItemDynamicDatas（必须有 SalesItemId / Prices.PriceDatas /
//     DisplayOrder.Order / BuyLimits.{LimitPerAccount,AccountBoughtCount}）
//
// 少任何一边，商店「推荐」「物品」两页都空。这里按静态表逐条铺动态条目，价格按品质给。
//
// 精选页另外要三条数据：
//
//	GetStoreFeatured        → banner 列表（每项 {SalesItemId, Order, FeaturedId, Tag, Buttons[]}）
//	GetFeaturedItems        → {SalesItems:[salesItemId...]}（→ store.featuredItems）
//	GetLongFeaturedItems    → {SalesItems:[salesItemId...]}（→ store.longFeaturedItems）

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"repubg.local/server/internal/player"
)

type salesStaticRow struct {
	SalesItemId   string
	Features      []string
	ProductType   string
	ItemDescId    string
	Quality       int
	ProductAmount int
}

func (r salesStaticRow) hasFeature(f string) bool {
	for _, x := range r.Features {
		if x == f {
			return true
		}
	}
	return false
}

type salesStaticFile struct {
	SalesItemId string   `json:"SalesItemId"`
	Features    []string `json:"Features"`
	Product     struct {
		ProductType   string `json:"ProductType"`
		ProductID     string `json:"ProductId"`
		ItemDescId    string `json:"ItemDescId"`
		ProductAmount int    `json:"ProductAmount"`
		ItemViewData  struct {
			ItemDescId string `json:"ItemDescId"`
		} `json:"ItemViewData"`
	} `json:"Product"`
}

var salesCache sync.Map // root → []salesStaticRow

// salesStatic 读静态销售表（web/api/GetSalesItemStaticDatas.json），附带品质（查物品静态表）。
func (h *host) salesStatic() []salesStaticRow {
	if v, ok := salesCache.Load(h.root); ok {
		return v.([]salesStaticRow)
	}
	rows := h.loadSalesStatic()
	salesCache.Store(h.root, rows)
	return rows
}

func (h *host) loadSalesStatic() []salesStaticRow {
	path := filepath.Join(h.root, "api", "GetSalesItemStaticDatas.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		h.logf("warn", "销售静态表读取失败: %v（商店将为空）", err)
		return nil
	}
	var files []salesStaticFile
	if err := json.Unmarshal(raw, &files); err != nil {
		h.logf("warn", "销售静态表解析失败: %v", err)
		return nil
	}
	rows := make([]salesStaticRow, 0, len(files))
	for _, f := range files {
		id := f.Product.ItemViewData.ItemDescId
		if id == "" {
			id = f.Product.ItemDescId
		}
		if id == "" {
			id = f.Product.ProductID
		}
		amount := f.Product.ProductAmount
		if amount < 1 {
			amount = 1
		}
		rows = append(rows, salesStaticRow{
			SalesItemId:   f.SalesItemId,
			Features:      f.Features,
			ProductType:   f.Product.ProductType,
			ItemDescId:    id,
			Quality:       h.itemStaticOf(id).Quality,
			ProductAmount: amount,
		})
	}
	h.logf("info", "销售静态表已载入：%d 条（商店用）", len(rows))
	return rows
}

// salesStaticByID 按 SalesItemId 找静态销售条目（BuyItem 用）。
func (h *host) salesStaticByID(id string) (salesStaticRow, bool) {
	for _, r := range h.salesStatic() {
		if r.SalesItemId == id {
			return r, true
		}
	}
	return salesStaticRow{}, false
}

// salesPrice 按品质给 G-Coin 标价（本地数值，仅供展示/购买扣款）。
func salesPrice(q int) int {
	switch {
	case q >= 10:
		return 9900
	case q == 9:
		return 4900
	case q == 8:
		return 2900
	case q == 7:
		return 1900
	case q == 6:
		return 1200
	default:
		return 500
	}
}

func (r salesStaticRow) unitPrice() int {
	if r.hasFeature("contraband") {
		return 200
	}
	return salesPrice(r.Quality)
}

type amountDiff struct {
	PrevValue  int64
	AfterValue int64
}

type storeAddedItem struct {
	ItemDescId string
	AmountDiff amountDiff
}

type storeAddedCurrency struct {
	CurrencyId string
	AmountDiff amountDiff
}

type storePayment struct {
	AddedItems      []storeAddedItem
	AddedCurrencies []storeAddedCurrency
	AddedGCoins     struct{ AmountDiff amountDiff }
}

func (h *host) buyStoreProduct(row salesStaticRow, total int) json.RawMessage {
	switch {
	case row.hasFeature("items") && row.ProductType == "item" && strings.HasPrefix(row.ItemDescId, "itemdesc."):
	case row.hasFeature("items") && row.ProductType == "currency" && strings.HasPrefix(row.ItemDescId, "currencydesc.") && row.ItemDescId != "currencydesc.gcoin":
	default:
		return envErrPayload("buy_item_failed", "暂不支持购买此商品类型")
	}
	result, err := h.purchaseStoreProduct(row, total)
	if err != nil {
		h.logf("warn", "BuyItem %s failed: %v", row.SalesItemId, err)
		return envErrPayload("buy_item_failed", err.Error())
	}
	h.push("PaymentTransactionFinished", "", map[string]any{"ResultCode": 0, "Store": result})
	return h.finishPurchase()
}

func (h *host) purchaseStoreProduct(row salesStaticRow, total int) (storePayment, error) {
	result := storePayment{AddedItems: []storeAddedItem{}, AddedCurrencies: []storeAddedCurrency{}}
	_, err := h.updateSave(func(sv *player.Save) error {
		before, err := debitGCoin(sv, row.unitPrice()*total)
		if err != nil {
			return err
		}
		result.AddedGCoins.AmountDiff = amountDiff{before, sv.Currencies["currencydesc.gcoin"]}
		if row.ProductType == "currency" {
			prev := sv.Currencies[row.ItemDescId]
			sv.Currencies[row.ItemDescId] += int64(total)
			result.AddedCurrencies = append(result.AddedCurrencies, storeAddedCurrency{row.ItemDescId, amountDiff{prev, sv.Currencies[row.ItemDescId]}})
			return nil
		}
		// Merge repeat purchases into an existing stack so inventory dedupe
		// cannot silently drop the newly paid quantity on the next read.
		prev := int64(0)
		stack := -1
		for i, item := range sv.Inventory {
			if item.ItemID == row.ItemDescId {
				prev += int64(item.Count)
				if stack < 0 {
					stack = i
				}
			}
		}
		if stack < 0 {
			sv.AddItem(row.ItemDescId, total, "store")
		} else {
			sv.Inventory[stack].Count += total
		}
		result.AddedItems = append(result.AddedItems, storeAddedItem{row.ItemDescId, amountDiff{prev, prev + int64(total)}})
		return nil
	})
	return result, err
}

// salesDynamic 生成 GetSalesItemDynamicDatas 的 Result 数组。
func (h *host) salesDynamic() []map[string]any {
	rows := h.salesStatic()
	out := make([]map[string]any, 0, len(rows))
	// 藏匿处箱子在静态表里同一 (ItemDescId, ProductAmount) 会重复多条销售项
	// （例 itemdesc.14100059 对应 salesitemdesc.4229–4234 六条，1 抽/10 连各三条）。
	// FE 的 groupContrabandItemById 按 ProductId(=ItemDescId) 分组后把 ProductAmount==1 放进
	// single、>1 放进 multi，逐条渲染购买按钮，于是同档位按钮重复出现。
	// 动态条目只输出每个 (ItemDescId, ProductAmount) 的第一条；salesStaticByID 仍按全表查找，
	// 被丢弃的 SalesItemId 在购买时照样能解析。
	seenContraband := make(map[string]bool, 256)
	for _, r := range rows {
		if r.hasFeature("contraband") {
			key := r.ItemDescId + "|" + strconv.Itoa(r.ProductAmount)
			if seenContraband[key] {
				continue
			}
			seenContraband[key] = true
		}
		price := r.unitPrice() * r.ProductAmount
		limit := 1
		if r.hasFeature("contraband") {
			// 藏匿处卡池：单抽 200 G-Coin、十连 2000 G-Coin（同一销售项按 ProductAmount 分 1/10）。
			// 之前用 salesPrice(Quality)（epic=500）算出来 500/5000，和客户端界面标价对不上。
			// LimitPerAccount=1 会让 FE 的 getMaxQuantity 把数量锁死在 1，单抽的 +/- 步进点不动，
			// 所以卡池条目放开到 99。
			limit = 99
		}
		out = append(out, map[string]any{
			"SalesItemId": r.SalesItemId,
			"Prices": map[string]any{
				// Currency 必须是短名（FE module 45147 `v(e)`: "gcoin"/"contrabandcoupon"/"cash"），
				// 给 "currencydesc.gcoin" 会在藏匿处页 e.y(currency) 返回 null → 崩在 V.isPaidCurrency。
				"PriceDatas": []any{map[string]any{
					"Currency":      "gcoin",
					"SellingPrice":  price,
					"OriginalPrice": price,
					"LocalPrice":    price,
					"ShowCurrency":  true,
				}},
			},
			"DisplayOrder": map[string]any{"Order": len(out) + 1},
			"BuyLimits":    map[string]any{"LimitPerAccount": limit, "AccountBoughtCount": 0},
		})
	}
	return out
}

// storeFeatured 商店「推荐」页横幅（GetStoreFeatured）。
//
// FE chunk 9619 `featured-banner` 组件（Vt/Xt）消费字段：
//
//	FeaturedId  → 图片 images/store-banner/<FeaturedId>.jpg
//	              标题/正文翻译键 STORE:FEATURED<FeaturedId>_TITLE_0 / _BODY_0
//	              （getTitleTr / getDescTr；ui_zh-CN.json 里已有 2611IVE1 / 2611PGCEVENTPASS / 2611WSUSMINI）
//	Order       → [...featuredList].sort((a,b)=>a.Order-b.Order)（main.js 3037993）
//	Buttons[]   → {Type, ...} 按钮；给空数组即可（不显示购买按钮，点不进去也不会崩）
//	EndTime     → canDisplayEndDate 读它，缺省则不显示倒计时
//
// 之前返回 [] 导致「推荐」页整页空白。
func (h *host) storeFeatured() []map[string]any {
	ids := []string{"2611IVE1", "2611IVE1STEPUP", "2611PGCEVENTPASS", "2611WSUSMINI"}
	out := make([]map[string]any, 0, len(ids))
	for i, id := range ids {
		out = append(out, map[string]any{
			"FeaturedId":  id,
			"SalesItemId": "",
			"Order":       i + 1,
			"Tag":         "",
			"Buttons":     []any{},
		})
	}
	return out
}

// featuredSalesIDs 取品质最高的「物品」类销售项（推荐页横向列表用）。
func (h *host) featuredSalesIDs(n int) []string {
	rows := h.salesStatic()
	type pick struct {
		id string
		q  int
	}
	picks := make([]pick, 0, 64)
	for _, r := range rows {
		if !r.hasFeature("items") || r.Quality < 9 {
			continue
		}
		picks = append(picks, pick{r.SalesItemId, r.Quality})
	}
	sort.SliceStable(picks, func(i, j int) bool { return picks[i].q > picks[j].q })
	if len(picks) > n {
		picks = picks[:n]
	}
	ids := make([]string, 0, len(picks))
	for _, p := range picks {
		ids = append(ids, p.id)
	}
	return ids
}
