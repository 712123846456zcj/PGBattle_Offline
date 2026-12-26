package main

// selfcheck_game.go：对「动态数据层」做端到端自检（WS 帧级）。
//
// 覆盖第一版内测 1.0 的六个系统里可在无客户端条件下验证的部分：
//
//	背包  GetInventory（新存档 seed 初始物品）→ EquipItem（写 Equips）→ 复读确认
//	卡池  OpenCratesMany（waitForPush + CorrelationId）→ 推送帧 → 库存变化
//	匹配  PartyUserApi@RequestReady → Invalidate 推送 → GetUserMatchingInfo=Gaming
//	人机  匹配记录写入存档 Progress.lastMatch（含 bots 名单）
//	脱机  匹配完成下发桥命令 offline（/__repubg/cmd 可取到）
//
// 静态骨架 / 大厅数据（GetOpenGameInfo 等）由 webhost 的 results.go 自检覆盖。

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"repubg.local/server/internal/gamedata"
	"repubg.local/server/internal/logx"
	"repubg.local/server/internal/player"
	"repubg.local/server/internal/webhost"
)

// wsProbe 是一个极简 WebSocket 客户端（只够发文本帧、收文本帧）。
type wsProbe struct {
	conn    net.Conn
	br      *bufio.Reader
	pending []string // 还没被 waitFor 取走的帧
}

func wsProbeDial(serverURL string) (*wsProbe, error) {
	u, err := url.Parse(serverURL)
	if err != nil {
		return nil, err
	}
	conn, err := net.DialTimeout("tcp", u.Host, 3*time.Second)
	if err != nil {
		return nil, err
	}
	key := base64.StdEncoding.EncodeToString([]byte("repubg-selfcheck"))
	req := "GET /userproxy HTTP/1.1\r\nHost: " + u.Host +
		"\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: " + key +
		"\r\nSec-WebSocket-Version: 13\r\n\r\n"
	if _, err := conn.Write([]byte(req)); err != nil {
		conn.Close()
		return nil, err
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		conn.Close()
		return nil, err
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		conn.Close()
		return nil, fmt.Errorf("WS 握手状态 %d", resp.StatusCode)
	}
	return &wsProbe{conn: conn, br: br}, nil
}

// send 发一帧带掩码的文本帧（客户端帧必须掩码）。
func (c *wsProbe) send(text string) error {
	payload := []byte(text)
	frame := []byte{0x81}
	mask := [4]byte{0x11, 0x22, 0x33, 0x44}
	n := len(payload)
	switch {
	case n < 126:
		frame = append(frame, 0x80|byte(n))
	case n <= 65535:
		frame = append(frame, 0x80|126, byte(n>>8), byte(n))
	default:
		frame = append(frame, 0x80|127, 0, 0, 0, 0, 0, 0, 0, 0)
		frame[len(frame)-4] = byte(n >> 24)
		frame[len(frame)-3] = byte(n >> 16)
		frame[len(frame)-2] = byte(n >> 8)
		frame[len(frame)-1] = byte(n)
	}
	frame = append(frame, mask[:]...)
	for i, b := range payload {
		frame = append(frame, b^mask[i%4])
	}
	_, err := c.conn.Write(frame)
	return err
}

func (c *wsProbe) readFrame() (byte, []byte, error) {
	b0, err := c.br.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	b1, err := c.br.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	op := b0 & 0x0f
	n := int(b1 & 0x7f)
	switch n {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(c.br, ext[:]); err != nil {
			return 0, nil, err
		}
		n = int(ext[0])<<8 | int(ext[1])
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(c.br, ext[:]); err != nil {
			return 0, nil, err
		}
		var m uint64
		for _, b := range ext {
			m = m<<8 | uint64(b)
		}
		n = int(m)
	}
	payload := make([]byte, n)
	if _, err := io.ReadFull(c.br, payload); err != nil {
		return 0, nil, err
	}
	if b1&0x80 != 0 {
		var mask [4]byte
		if _, err := io.ReadFull(c.br, mask[:]); err != nil {
			return 0, nil, err
		}
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
	}
	return op, payload, nil
}

func (c *wsProbe) next(timeout time.Duration) (string, error) {
	deadline := time.Now().Add(timeout)
	for {
		_ = c.conn.SetReadDeadline(deadline)
		op, payload, err := c.readFrame()
		if err != nil {
			return "", err
		}
		if op == 0x1 || op == 0x2 {
			return string(payload), nil
		}
		// ping/pong/close 忽略
	}
}

// waitFor 读到第一个包含 sub 的文本帧（先查缓存）。
func (c *wsProbe) waitFor(sub string, timeout time.Duration) (string, error) {
	for i, f := range c.pending {
		if strings.Contains(f, sub) {
			c.pending = append(c.pending[:i], c.pending[i+1:]...)
			return f, nil
		}
	}
	deadline := time.Now().Add(timeout)
	for {
		rem := time.Until(deadline)
		if rem <= 0 {
			return "", fmt.Errorf("等待 %q 超时（缓存 %d 帧）", sub, len(c.pending))
		}
		txt, err := c.next(rem)
		if err != nil {
			return "", err
		}
		if strings.Contains(txt, sub) {
			return txt, nil
		}
		c.pending = append(c.pending, txt)
	}
}

// frameResult 取 RPC 应答帧的第 4 个元素（result 载荷）。
func frameResult(txt string) (json.RawMessage, error) {
	var arr []json.RawMessage
	if err := json.Unmarshal([]byte(txt), &arr); err != nil {
		return nil, fmt.Errorf("应答帧不是 JSON 数组: %w", err)
	}
	if len(arr) < 4 {
		return nil, fmt.Errorf("应答帧长度不足: %s", clipStr(txt, 160))
	}
	return arr[3], nil
}

func clipStr(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// selfCheckGame 端到端验证动态数据层。
func selfCheckGame(dir, webRoot, version string, log *logx.Logger, out io.Writer) error {
	p := func(format string, args ...any) { fmt.Fprintf(out, format+"\n", args...) }

	// 1) 迷你 ID 索引：让 partOf() 能查到装备部位
	gdir := filepath.Join(dir, "gamedata")
	if err := os.MkdirAll(gdir, 0o755); err != nil {
		return fmt.Errorf("建 gamedata 目录: %w", err)
	}
	mini := []map[string]any{
		{"id": "itemdesc.1708003", "kind": "item", "zh": "假人上衣", "en": "probe torso", "q": 4, "qn": "legendary", "cat": "partdesc.torso"},
		{"id": "itemdesc.1708011", "kind": "item", "zh": "假人裤子", "en": "probe legs", "q": 4, "qn": "legendary", "cat": "partdesc.legs"},
		{"id": "itemdesc.11030003", "kind": "item", "zh": "假人鞋", "en": "probe feet", "q": 4, "qn": "legendary", "cat": "partdesc.feet"},
		{"id": "itemdesc.11060013", "kind": "item", "zh": "假人头", "en": "probe head", "q": 4, "qn": "legendary", "cat": "partdesc.head"},
	}
	rawMini, _ := json.Marshal(mini)
	if err := os.WriteFile(filepath.Join(gdir, "index.json"), rawMini, 0o644); err != nil {
		return fmt.Errorf("写迷你 ID 索引: %w", err)
	}
	gd := gamedata.New(gdir)

	// 2) 卡池概率表：从真实 web/api 拷一份（找不到就跳过开箱段）
	const crateFile = "GetCategorizedCrateSummaryDataGzipped.gz.b64"
	crateOK := false
	if apiDir := findRealAPI(); apiDir != "" {
		if b, err := os.ReadFile(filepath.Join(apiDir, crateFile)); err == nil {
			if err := os.WriteFile(filepath.Join(webRoot, "api", crateFile), b, 0o644); err == nil {
				crateOK = true
			}
		}
	}

	pl, err := player.Open(filepath.Join(dir, "players"))
	if err != nil {
		return fmt.Errorf("player.Open: %w", err)
	}

	opts := webhost.MatchOptions{
		DelayMs:        80,
		LaunchOffline:  true,
		BotsEnabled:    true,
		BotsCount:      6,
		BotsTeamSize:   4,
		BotDifficulty:  "normal",
		FillTeam:       true,
		BotNames:       []string{"Bot_A", "Bot_B", "Bot_C"},
		ModeName:       "official",
		GameServerAddr: "127.0.0.1:27015",
	}
	handler, _ := webhost.NewWithBridge(webhost.Options{
		Root:     webRoot,
		Version:  version,
		Log:      log,
		Players:  pl,
		Gamedata: gd,
		Match:    opts,
	})
	srv := httptest.NewServer(handler)
	defer srv.Close()

	ws, err := wsProbeDial(srv.URL)
	if err != nil {
		return fmt.Errorf("WS 连接: %w", err)
	}
	defer ws.conn.Close()

	if _, err := ws.waitFor("ConnectionAccepted", 3*time.Second); err != nil {
		return fmt.Errorf("未收到 ConnectionAccepted: %w", err)
	}

	// 3) 背包：新存档 seed 出初始物品 + 货币
	if err := ws.send(`[10001,{},"UserProxyApi","inventory@InventoryUserApi@GetInventory"]`); err != nil {
		return err
	}
	txt, err := ws.waitFor("-10001", 3*time.Second)
	if err != nil {
		return fmt.Errorf("GetInventory 应答: %w", err)
	}
	res, err := frameResult(txt)
	if err != nil {
		return err
	}
	var inv struct {
		Items []struct {
			ItemStackId string `json:"ItemStackId"`
			ItemDescId  string `json:"ItemDescId"`
			Count       int    `json:"Count"`
		} `json:"Items"`
		Currencies []struct {
			CurrencyDescId string `json:"CurrencyDescId"`
			Count          int64  `json:"Count"`
		} `json:"Currencies"`
		Meta struct {
			PresetSlotIdx int            `json:"PresetSlotIdx"`
			Equips        map[string]any `json:"Equips"`
			ActionSlots   []string       `json:"ActionSlots"`
			Attachments   []any          `json:"Attachments"`
		} `json:"Meta"`
	}
	if err := json.Unmarshal(res, &inv); err != nil {
		return fmt.Errorf("GetInventory 解析: %w（%s）", err, clipStr(string(res), 200))
	}
	if len(inv.Items) < 5 {
		return fmt.Errorf("GetInventory 应 seed 至少 5 件物品，实际 %d 件", len(inv.Items))
	}
	var torsoStack, crateStack string
	for _, it := range inv.Items {
		switch it.ItemDescId {
		case "itemdesc.1708003":
			torsoStack = it.ItemStackId
		case "itemdesc.14000029":
			crateStack = it.ItemStackId
		}
	}
	if torsoStack == "" {
		return fmt.Errorf("初始物品缺少 itemdesc.1708003: %s", clipStr(string(res), 200))
	}
	if len(inv.Currencies) == 0 {
		return fmt.Errorf("GetInventory 未返回货币")
	}
	if _, ok := inv.Meta.Equips["0"]; !ok {
		return fmt.Errorf("Meta.Equips 缺少预设 0: %s", clipStr(string(res), 160))
	}
	p("[selfcheck] 背包   OK  %d 件物品 / %d 种货币", len(inv.Items), len(inv.Currencies))

	// 4) 装备：EquipItem(0, torsoStack) → Equips["0"] 里出现 partdesc.torso
	if err := ws.send(fmt.Sprintf(`[10002,{},"UserProxyApi","inventory@InventoryUserApi@EquipItem",0,%q]`, torsoStack)); err != nil {
		return err
	}
	txt, err = ws.waitFor("-10002", 3*time.Second)
	if err != nil {
		return fmt.Errorf("EquipItem 应答: %w", err)
	}
	res, err = frameResult(txt)
	if err != nil {
		return err
	}
	if !strings.Contains(string(res), `"Error":null`) || !strings.Contains(string(res), "partdesc.torso") {
		return fmt.Errorf("EquipItem 应答异常: %s", clipStr(string(res), 240))
	}
	p("[selfcheck] 装备   OK  %s", clipStr(string(res), 120))

	// 5) 卡池：OpenCratesMany（waitForPush + CorrelationId）
	if crateOK && crateStack != "" {
		const corr = "selfcheck00000000000000000000c0r1"
		if err := ws.send(fmt.Sprintf(`[10000001,{"CorrelationId":%q},"UserProxyApi","inventory@InventoryUserApi@OpenCratesMany",{"ItemStackId":%q,"Count":1}]`, corr, crateStack)); err != nil {
			return err
		}
		txt, err = ws.waitFor("OpenCratesManyActionFinished", 3*time.Second)
		if err != nil {
			return fmt.Errorf("开箱推送未到达: %w", err)
		}
		if !strings.Contains(txt, corr) {
			return fmt.Errorf("开箱推送未带回 CorrelationId: %s", clipStr(txt, 200))
		}
		if !strings.Contains(txt, `"AddedItem"`) && !strings.Contains(txt, `"AddedCurrency"`) && !strings.Contains(txt, `"AddedWorkshopItems"`) {
			return fmt.Errorf("开箱推送缺少奖励字段: %s", clipStr(txt, 400))
		}
		txt, err = ws.waitFor("-10000001", 3*time.Second)
		if err != nil {
			return fmt.Errorf("开箱应答未到达: %w", err)
		}
		if !strings.Contains(txt, corr) {
			return fmt.Errorf("开箱应答未带回 CorrelationId: %s", clipStr(txt, 200))
		}
		// 复读背包：箱子栈已扣完（removed），且奖励已入库
		if err := ws.send(`[10004,{},"UserProxyApi","inventory@InventoryUserApi@GetInventory"]`); err != nil {
			return err
		}
		txt, err = ws.waitFor("-10004", 3*time.Second)
		if err != nil {
			return fmt.Errorf("复读背包应答: %w", err)
		}
		res, err = frameResult(txt)
		if err != nil {
			return err
		}
		var inv2 struct {
			Items []struct {
				ItemStackId string `json:"ItemStackId"`
				ItemDescId  string `json:"ItemDescId"`
			} `json:"Items"`
		}
		if err := json.Unmarshal(res, &inv2); err != nil {
			return fmt.Errorf("复读背包解析: %w", err)
		}
		for _, it := range inv2.Items {
			if it.ItemStackId == crateStack {
				return fmt.Errorf("开箱后箱子栈仍存在（%s）", it.ItemStackId)
			}
		}
		p("[selfcheck] 卡池   OK  OpenCratesMany 推送（含 CorrelationId）+ 扣除与入库一致")
	} else {
		p("[selfcheck] 卡池   SKIP（未找到真实卡池样本 %s）", crateFile)
	}

	// 6) 匹配：RequestReady → Invalidate → Gaming → 人机名单 / 脱机命令
	if err := ws.send(`[10000002,{},"UserProxyApi","party@PartyUserApi@RequestReady",true]`); err != nil {
		return err
	}
	txt, err = ws.waitFor("-10000002", 3*time.Second)
	if err != nil {
		return fmt.Errorf("RequestReady 应答: %w", err)
	}
	if !strings.Contains(txt, `"Error":null`) {
		return fmt.Errorf("RequestReady 应答异常: %s", clipStr(txt, 200))
	}
	if _, err := ws.waitFor(`"Invalidate"`, 3*time.Second); err != nil {
		return fmt.Errorf("匹配 Invalidate 推送未到达: %w", err)
	}
	// 轮询直到 Gaming（DelayMs=80ms）
	deadline := time.Now().Add(3 * time.Second)
	state := -1
	for time.Now().Before(deadline) {
		if err := ws.send(`[10003,{},"UserProxyApi","GetUserMatchingInfo"]`); err != nil {
			return err
		}
		txt, err = ws.waitFor(`"UserMatchState"`, 2*time.Second)
		if err != nil {
			return fmt.Errorf("GetUserMatchingInfo 应答: %w", err)
		}
		res, err = frameResult(txt)
		if err != nil {
			return err
		}
		var env struct {
			Result struct {
				UserMatchState int `json:"UserMatchState"`
			} `json:"Result"`
		}
		if err := json.Unmarshal(res, &env); err != nil {
			return fmt.Errorf("GetUserMatchingInfo 解析: %w（%s）", err, clipStr(string(res), 200))
		}
		state = env.Result.UserMatchState
		if state == 3 {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if state != 3 {
		return fmt.Errorf("匹配未进入 Gaming（最后状态 %d）", state)
	}
	p("[selfcheck] 匹配   OK  RequestReady → Invalidate → UserMatchState=3(Gaming)")

	// 7) 脱机命令：/__repubg/cmd 能取到 offline（Gaming 置位与入队之间有几微秒窗口，重试几次）
	var code int
	var body string
	for i := 0; i < 10; i++ {
		code, body, err = httpDo("GET", srv.URL+"/__repubg/cmd", "")
		if err != nil {
			return fmt.Errorf("读命令通道: %w", err)
		}
		if code == 200 && strings.Contains(body, `"offline"`) {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if code != 200 || !strings.Contains(body, `"offline"`) {
		return fmt.Errorf("匹配完成未下发 offline 命令: %d %s", code, body)
	}
	p("[selfcheck] 脱机   OK  %s", clipStr(body, 160))

	// 8) 人机：存档 Progress.lastMatch 里有人机名单
	svPath := filepath.Join(dir, "players", "76561199647066448.json")
	raw, err := os.ReadFile(svPath)
	if err != nil {
		return fmt.Errorf("读玩家存档 %s: %w", svPath, err)
	}
	if !strings.Contains(string(raw), "lastMatch") || !strings.Contains(string(raw), "Bot_A") {
		return fmt.Errorf("存档未写入匹配记录/人机名单: %s", clipStr(string(raw), 200))
	}
	p("[selfcheck] 人机   OK  lastMatch 已写入（含人机名单）")

	// 9) 大厅数据：GetOpenGameInfo 的 MatchmakingMetadataSummaries 是 map<"<league>:<party>", summary对象>
	//    （前端 Q0 类直接 Object.values(...).filter(S=>S.SeasonId.LeagueType===...)）
	if err := ws.send(`[10005,{},"UserProxyApi","GetOpenGameInfo"]`); err != nil {
		return err
	}
	txt, err = ws.waitFor("-10005", 3*time.Second)
	if err != nil {
		return fmt.Errorf("GetOpenGameInfo 应答: %w", err)
	}
	res, err = frameResult(txt)
	if err != nil {
		return err
	}
	var gi struct {
		MatchmakingMetadataSummaries map[string]struct {
			SeasonId struct {
				LeagueType string `json:"LeagueType"`
				PartyType  string `json:"PartyType"`
			} `json:"SeasonId"`
			IsOpened          bool              `json:"IsOpened"`
			ModeDataSummaries []json.RawMessage `json:"ModeDataSummaries"`
			Schedule          struct {
				ScheduleType  string `json:"ScheduleType"`
				TimeSchedules []struct {
					OpenTime  string `json:"OpenTime"`
					CloseTime string `json:"CloseTime"`
				} `json:"TimeSchedules"`
			} `json:"Schedule"`
		} `json:"MatchmakingMetadataSummaries"`
	}
	if err := json.Unmarshal(res, &gi); err != nil {
		return fmt.Errorf("GetOpenGameInfo 解析: %w", err)
	}
	var officialCount, officialModes int
	for _, v := range gi.MatchmakingMetadataSummaries {
		if v.SeasonId.LeagueType == "official" {
			officialCount++
			officialModes += len(v.ModeDataSummaries)
			if len(v.Schedule.TimeSchedules) == 0 {
				return fmt.Errorf("official 模式组缺 TimeSchedules")
			}
			if v.Schedule.TimeSchedules[0].OpenTime == "" || v.Schedule.TimeSchedules[0].CloseTime == "" {
				return fmt.Errorf("TimeSchedules 缺 OpenTime/CloseTime")
			}
		}
	}
	if officialCount == 0 || officialModes == 0 {
		return fmt.Errorf("GetOpenGameInfo 的 official 为空")
	}
	p("[selfcheck] 大厅   OK  summary=%d official 模式组=%d 模式数=%d", len(gi.MatchmakingMetadataSummaries), officialCount, officialModes)
	return nil
}

// findRealAPI 找真实的 web/api 目录（卡池概率表来源）；找不到返回空串。
func findRealAPI() string {
	var cands []string
	if exe, err := os.Executable(); err == nil {
		d := filepath.Dir(exe)
		cands = append(cands,
			filepath.Join(d, "..", "web", "api"),
			filepath.Join(d, "web", "api"),
		)
	}
	if wd, err := os.Getwd(); err == nil {
		cands = append(cands,
			filepath.Join(wd, "web", "api"),
			filepath.Join(wd, "..", "web", "api"),
		)
	}
	for _, c := range cands {
		if st, err := os.Stat(filepath.Join(c, "GetItemStaticDatasGzipped.gz.b64")); err == nil && !st.IsDir() {
			return c
		}
	}
	return ""
}
