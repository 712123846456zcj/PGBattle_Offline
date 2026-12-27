package webhost

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"repubg.local/server/internal/crate"
	"repubg.local/server/internal/player"
)

func purchaseFixture(t *testing.T, initial int64) *host {
	t.Helper()
	db, err := player.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	table, err := crate.Load(filepath.Join("..", "crate", "testdata"))
	if err != nil {
		t.Fatal(err)
	}
	fixture := filepath.Join(t.TempDir(), "web")
	if err := os.MkdirAll(filepath.Join(fixture, "api"), 0755); err != nil {
		t.Fatal(err)
	}
	const salesFile = "GetSalesItemStaticDatas.json"
	raw, err := os.ReadFile(filepath.Join("testdata", salesFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixture, "api", salesFile), raw, 0644); err != nil {
		t.Fatal(err)
	}
	h := &host{root: fixture, players: db, accountID: 1, crates: table, drawMode: crate.DrawModeSpecific, drawTarget: "itemdesc.12014049"}
	_, err = h.updateSave(func(s *player.Save) error { s.Currencies["currencydesc.gcoin"] = initial; return nil })
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func buyFixture(t *testing.T, h *host, id string, success bool) {
	t.Helper()
	raw, _ := json.Marshal(id)
	result := h.opBuyItem([]json.RawMessage{raw, json.RawMessage(`"gcoin"`), json.RawMessage(`1`)})
	var envelope struct {
		Result *struct{ ResultCode int }
		Error  json.RawMessage
	}
	if err := json.Unmarshal(result, &envelope); err != nil {
		t.Fatal(err)
	}
	if success != (envelope.Result != nil && envelope.Result.ResultCode == 0 && string(envelope.Error) == "null") {
		t.Fatalf("purchase %s: %s", id, result)
	}
}

func TestGCoinClientMergeAfterCratePurchase(t *testing.T) {
	h := purchaseFixture(t, 400)
	// 2611 merges new buckets into the preceding map before summing totals.
	client := map[string]any{}
	for i, want := range []int64{400, 200, 0} {
		if i > 0 {
			buyFixture(t, h, "salesitemdesc.5378", true)
		}
		for k, v := range h.gcoinInfoPayload() {
			client[k] = v
		}
		var total int64
		for _, v := range client {
			total += v.(map[string]any)["Total"].(int64)
		}
		if len(client) != 1 || total != want {
			t.Fatalf("wallet = %v, want %d", client, want)
		}
	}
	buyFixture(t, h, "salesitemdesc.5378", false)
	sv, err := h.saveForRead()
	if err != nil {
		t.Fatal(err)
	}
	if sv.Currencies["currencydesc.gcoin"] != 0 || sv.Currencies["currencydesc.scrap"] != starterCurrencies["currencydesc.scrap"]+20 {
		t.Fatalf("unexpected balances: %v", sv.Currencies)
	}
	for _, it := range sv.Inventory {
		if it.ItemID == "itemdesc.12014049" {
			return
		}
	}
	t.Fatal("chroma not granted")
}

func TestStorePurchaseDoesNotOpenCrate(t *testing.T) {
	h := purchaseFixture(t, 100000)
	h.crates = nil // a normal item purchase must not depend on any crate table
	item, ok := h.salesStaticByID("salesitemdesc.211")
	if !ok || item.ItemDescId != "itemdesc.45000003" {
		t.Fatalf("wrong item: %+v", item)
	}
	buyFixture(t, h, item.SalesItemId, true)
	result, err := h.purchaseStoreProduct(item, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.AddedItems) != 1 || result.AddedItems[0].AmountDiff != (amountDiff{1, 2}) || result.AddedCurrencies == nil || result.AddedGCoins.AmountDiff != (amountDiff{100000 - int64(item.unitPrice()), 100000 - 2*int64(item.unitPrice())}) {
		t.Fatalf("bad Store payload: %+v", result)
	}
	coupon, ok := h.salesStaticByID("salesitemdesc.1621")
	if !ok || coupon.ItemDescId != "currencydesc.contrabandcoupon" {
		t.Fatalf("wrong currency product: %+v", coupon)
	}
	buyFixture(t, h, coupon.SalesItemId, true)
	sv, err := h.saveForRead()
	if err != nil {
		t.Fatal(err)
	}
	if got := sv.Currencies[coupon.ItemDescId]; got != starterCurrencies[coupon.ItemDescId]+1 {
		t.Fatalf("coupon balance = %d", got)
	}
	for _, it := range sv.Inventory {
		if it.ItemID == item.ItemDescId && it.Count == 2 {
			return
		}
	}
	t.Fatal("paid items not present after save reload")
}

func TestContrabandCardGrade(t *testing.T) {
	for _, tc := range []struct {
		quality int
		reward  string
		want    int
	}{
		{5, "special", 10}, {6, "rare", 10}, {7, "elite", 20},
		{8, "epic", 30}, {9, "legendary", 40}, {10, "ultimate", 40},
		{0, "MYTHIC", 40}, {0, "epic", 30},
	} {
		if got := contrabandCardGrade(tc.quality, crate.Reward{Quality: tc.reward, PreviewCategory: "CHROMA"}); got != tc.want {
			t.Errorf("quality %d (%s): grade %d, want %d", tc.quality, tc.reward, got, tc.want)
		}
	}
}

func TestContrabandSingleAndTenUpdateWalletWithoutStacking(t *testing.T) {
	h := purchaseFixture(t, 2200)
	client := map[string]any{}
	for _, step := range []struct {
		id   string
		want int64
	}{{"", 2200}, {"salesitemdesc.5378", 2000}, {"salesitemdesc.5379", 0}} {
		if step.id != "" {
			buyFixture(t, h, step.id, true)
		}
		for key, bucket := range h.gcoinInfoPayload() {
			client[key] = bucket
		}
		if len(client) != 1 || client[localGCoinBucket].(map[string]any)["Total"] != step.want {
			t.Fatalf("after %s: merged wallet %v, want %d", step.id, client, step.want)
		}
	}
	buyFixture(t, h, "salesitemdesc.5379", false)
}
