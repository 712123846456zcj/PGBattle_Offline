package webhost

import (
	"encoding/json"

	"repubg.local/server/internal/player"
)

// lobbycustomize.go 下发 LobbyCustomizeInitialized —— 3D 大厅场景（Solo / DuoOrSquad）的开关。
//
// 为什么必须有这条推送：前端大厅场景不是写死 Basic 的，而是由「装备的大厅」决定。
// 链路（main.js 逐条核实）：
//
//	更新处理器 K$（main.js 3421096）：
//	    LobbyCustomizeInitialized({customLobbyEquipData}) → dispatch Mu.dW({equippedLobby})
//	组件 Ig.updateLobbyScene（main.js ~1916400 / 1916600）：
//	    combineLatest([lobbyEquipData$, PartyUsers.length])
//	      .subscribe(([equipped, n]) =>
//	          isEquipDefaultLobby(equipped)
//	            ? defaultLobbyService.showDefaultLobbyScene(n, competitive)   // ← 3D 大厅
//	            : customLobbyService.showCustomLobbyScene(equipped, competitive))
//	isEquipDefaultLobby(t) = !t || "Default" === t.LobbyId
//	defaultLobbyService.showDefaultLobbyScene(t, i)（main.js ~1916300）：
//	    changeScene(i ? (1===t ? COMPETITIVE_SOLO : COMPETITIVE_DUO_OR_SQUAD)
//	                  : (1===t ? SOLO : DUO_OR_SQUAD), FadeInOut)
//
// 没有这条推送时 customLobby.equippedLobby 一直是 null，选择器 wc.wZ 把它投影成
// `{VehicleOptions:null}`（truthy 但没有 LobbyId）→ isEquipDefaultLobby 为 false →
// 走 showCustomLobbyScene(undefined) → 日志里 changeSceneWithLobbyCustomizing 的 JSON
// 缺 sceneName 键 → 原生层停在 Basic 黑背景，开始游戏大厅没有 3D 场景也没有人物模型。
//
// 参数表（work/ws_push_table.txt，来自 main.js Ec 映射）：
//	LobbyCustomizeInitialized: ["customLobbyEquipData"]
//
// customLobbyEquipData 形状（main.js 37277 的 wZ 选择器与 881000 的适配器逐字段对出）：
//	{LobbyId, Weapons, Vehicles, VehicleOptions, Mannequins}
// 选 "Default" 时其它四项用空对象即可；前端对它们都做了 null/undefined 保护。

// defaultLobbyEquipData 未保存过自定义大厅时的默认值（Default = 默认 3D 大厅 Scene）。
func defaultLobbyEquipData() map[string]any {
	return map[string]any{
		"LobbyId":        "Default",
		"Weapons":        map[string]any{},
		"Vehicles":       map[string]any{},
		"VehicleOptions": map[string]any{},
		"Mannequins":     map[string]any{},
	}
}

// normalizeLobbyEquipData 补全五个字段，避免 FE 侧读到 undefined 键。
func normalizeLobbyEquipData(in map[string]any) map[string]any {
	out := defaultLobbyEquipData()
	id, _ := in["LobbyId"].(string)
	if id == "" {
		id = "Default"
	}
	out["LobbyId"] = id
	for _, k := range []string{"Weapons", "Vehicles", "VehicleOptions", "Mannequins"} {
		if v, ok := in[k]; ok {
			out[k] = v
		}
	}
	return out
}

// lobbyCustomizeEquipData 构造 LobbyCustomizeInitialized 的 customLobbyEquipData。
// 读取存档 Extras["lobbyCustom"]（由 ChangeEquipedCustomLobby 写入），没有则回 Default。
func (h *host) lobbyCustomizeEquipData() map[string]any {
	if sv, err := h.saveForRead(); err == nil && sv != nil {
		if m, ok := sv.Extras["lobbyCustom"].(map[string]any); ok && len(m) > 0 {
			return normalizeLobbyEquipData(m)
		}
	}
	return defaultLobbyEquipData()
}

// opChangeEquipedCustomLobby 保存用户选的大厅（ChangeEquipedCustomLobby(lobbyEquipData, elapsedTime)）。
// 前端成功后会自己 dispatch Mu.E$({equippedLobby})；这里额外落盘并推一次
// LobbyCustomizeInitialized，使重连 / 切换后大厅不回退到 Basic 黑背景。
func (h *host) opChangeEquipedCustomLobby(args []json.RawMessage) json.RawMessage {
	var data map[string]any
	if len(args) > 0 {
		_ = json.Unmarshal(args[0], &data)
	}
	if data == nil {
		return envErrPayload("bad_arg", "缺少大厅数据")
	}
	data = normalizeLobbyEquipData(data)
	if _, err := h.updateSave(func(sv *player.Save) error {
		if sv.Extras == nil {
			sv.Extras = map[string]any{}
		}
		sv.Extras["lobbyCustom"] = data
		return nil
	}); err != nil {
		h.logf("warn", "ChangeEquipedCustomLobby 保存失败: %v", err)
		return envErrPayload("lobby_custom_save_failed", err.Error())
	}
	h.logf("info", "保存自定义大厅 %s", data["LobbyId"])
	h.pushLobbyCustomize()
	return envOKPayload(map[string]any{})
}

// pushLobbyCustomize 立即推一条 LobbyCustomizeInitialized（参数按 Ec 表逐位置展开）。
func (h *host) pushLobbyCustomize() {
	h.push("LobbyCustomizeInitialized", "", h.lobbyCustomizeEquipData())
}

// markLobbyCustomizePush 表示需要重发一次 LobbyCustomizeInitialized（连接建立时调用）。
func (h *host) markLobbyCustomizePush() {
	h.lobbyCustomizeDirty.Store(true)
}

// flushLobbyCustomizePush 在 WS 回包之后把待推送的 LobbyCustomizeInitialized 发出去。
func (h *host) flushLobbyCustomizePush() {
	if !h.lobbyCustomizeDirty.Swap(false) {
		return
	}
	if !h.hasConn() {
		h.lobbyCustomizeDirty.Store(true)
		return
	}
	h.pushLobbyCustomize()
}
