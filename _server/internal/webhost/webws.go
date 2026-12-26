package webhost

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// wsMagic 是 RFC6455 规定的握手常量。
const wsMagic = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

// 从 main.64f8c3da...js 里逆出来的协议事实（2026-11-29 00:15）：
//
//	客户端 → 服务端： [0,<corr>,"UserProxyApi","Heartbeat"]        每 30 秒
//	服务端 → 客户端： [0,<corr>,"UserProxyApi","Ping"]             心跳应答（method 必须是 Ping）
//	服务端 → 客户端： [0,<corr>,"UserProxyApi","ConnectionAccepted",<accountId>,<initialUserData>]
//
// 前端状态机：disconnected(0) → connecting(1) → connected(2) → accepted(3)。
// **只有收到 ConnectionAccepted 才会进入 accepted**，之前所有业务调用都会被 send() 拦掉。
// 收到后调用 handleAccept()，其中会执行 window.FEToUnrealApi.userConnectedToLobby(accountId, ZkLoginToken)
// —— 这一步就是让原生层从「已连接。正在等待响应…」走到大厅的关键。
func (h *host) serveWS(w http.ResponseWriter, r *http.Request) {
	key := r.Header.Get("Sec-WebSocket-Key")
	if key == "" {
		http.Error(w, "missing Sec-WebSocket-Key", http.StatusBadRequest)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijack unsupported", http.StatusInternalServerError)
		return
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		h.logf("warn", "ws hijack 失败: %v", err)
		return
	}
	sum := sha1.Sum([]byte(key + wsMagic))
	accept := base64.StdEncoding.EncodeToString(sum[:])
	resp := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + accept + "\r\n\r\n"
	if _, err := conn.Write([]byte(resp)); err != nil {
		_ = conn.Close()
		return
	}
	h.logf("info", "ws 接入 %s %s", r.RemoteAddr, r.URL.Path)

	c := &wsConn{conn: conn}
	h.addConn(c)
	// 连上后第一帧业务调用回包完毕就会推一次 PartyDataViewChanged（大厅主区渲染依赖它）
	// 与 LobbyCustomizeInitialized（3D 大厅场景 Solo/DuoOrSquad 依赖它）。
	h.markPartyPush()
	h.markLobbyCustomizePush()

	// 握手后立刻下发 ConnectionAccepted，把前端从 connected 推到 accepted。
	acc := []byte(h.acceptedFrame())
	if err := c.write(0x1, acc); err != nil {
		h.delConn(c)
		_ = conn.Close()
		return
	}
	h.logf("info", "ws 已下发 ConnectionAccepted (%d B)", len(acc))

	go h.wsLoop(c, rw.Reader, r.RemoteAddr)
}

func (h *host) wsLoop(c *wsConn, br *bufio.Reader, remote string) {
	conn := c.conn
	defer func() {
		h.delConn(c)
		_ = conn.Close()
	}()
	frames := 0
	for {
		hdr := make([]byte, 2)
		if _, err := io.ReadFull(br, hdr); err != nil {
			break
		}
		opcode := hdr[0] & 0x0f
		masked := hdr[1]&0x80 != 0
		length := uint64(hdr[1] & 0x7f)
		switch length {
		case 126:
			ext := make([]byte, 2)
			if _, err := io.ReadFull(br, ext); err != nil {
				return
			}
			length = uint64(binary.BigEndian.Uint16(ext))
		case 127:
			ext := make([]byte, 8)
			if _, err := io.ReadFull(br, ext); err != nil {
				return
			}
			length = binary.BigEndian.Uint64(ext)
		}
		if length > 8<<20 {
			h.logf("warn", "ws 帧过大 %d，断开 %s", length, remote)
			return
		}
		var mask [4]byte
		if masked {
			if _, err := io.ReadFull(br, mask[:]); err != nil {
				return
			}
		}
		payload := make([]byte, length)
		if _, err := io.ReadFull(br, payload); err != nil {
			return
		}
		if masked {
			for i := range payload {
				payload[i] ^= mask[i%4]
			}
		}
		frames++

		switch opcode {
		case 0x8:
			h.logf("info", "ws 关闭 %s（共 %d 帧）", remote, frames)
			return
		case 0x9:
			_ = c.write(0xA, payload)
			continue
		case 0x1, 0x2:
		default:
			continue
		}

		id, corr, method, args := wsParse(payload)
		h.logf("info", "ws 帧#%d op=%d len=%d 方法=%s corr=%s body=%s", frames, opcode, length, method, corr, clip(string(payload), 400))

		// 前端可能在我们握手后几十毫秒才挂上监听，早发的 ConnectionAccepted 会被丢掉，
		// 于是原生层永远停在“已连接。正在等待响应…”。前 6 帧里重复补发，直到看到业务调用。
		if frames <= 2 {
			if err := c.write(0x1, []byte(h.acceptedFrame())); err != nil {
				return
			}
			h.logf("debug", "ws 补发 ConnectionAccepted（帧#%d 前）", frames)
		}

		reply := h.wsReply(id, method, corr, args)
		if reply == "" {
			continue
		}
		if err := c.write(0x1, []byte(reply)); err != nil {
			return
		}
		h.logf("info", "ws 回包 方法=%s -> %s", method, clip(reply, 260))

		// 回包之后再把待推送的 partyDataView / LobbyCustomizeInitialized 发出去（首帧后必推一次）。
		h.flushPartyPush()
		h.flushLobbyCustomizePush()
	}
	h.logf("info", "ws 断开 %s，共 %d 帧", remote, frames)
}

// wsParse 拆 [id, metadata, "UserProxyApi", "Method", ...args]。
//
// metadata 只在调用带 {waitForPush:[...]} 时才含 CorrelationId（32 位 hex，uuid 去横线）；
// 服务端应答与推送都要把同一个值带回去，前端据此把推送归到挂起的请求上。
func wsParse(b []byte) (id json.RawMessage, corr, method string, args []json.RawMessage) {
	var arr []json.RawMessage
	if err := json.Unmarshal(b, &arr); err != nil || len(arr) < 4 {
		return nil, "", "", nil
	}
	id = arr[0]
	if len(arr[1]) > 0 {
		var meta struct {
			CorrelationId string `json:"CorrelationId"`
		}
		if json.Unmarshal(arr[1], &meta) == nil {
			corr = meta.CorrelationId
		}
	}
	_ = json.Unmarshal(arr[3], &method)
	args = arr[4:]
	return id, corr, method, args
}

// wsReply 生成服务端应答。
//
// 前端 listenWsMessages 的解析规则（main.js 1:150865 附近）：
//
//	N[0]==0  → 推送（void call），N[3] 是方法名，N.slice(4) 按参数表映射
//	N[0]<0   → 返回（return），id=-N[0]，N[2]=success，N[3]=result
//	N[0]>0   → 报错「Rpc: normal call is not allowed」
//
// 所以业务调用的应答必须是**负 id**：客户端请求 id=10000 → 回 [-10000,<corr>,true,<result>]。
func (h *host) wsReply(id json.RawMessage, method, corr string, args []json.RawMessage) string {
	if method == "" {
		return ""
	}
	reqCorr := h.newCorr()
	if strings.EqualFold(method, "heartbeat") {
		// 方法名必须是 Ping，前端据此判定心跳到达
		return fmt.Sprintf(`[0,%q,"UserProxyApi","Ping"]`, reqCorr)
	}
	neg, ok := negateID(id)
	if !ok {
		h.logf("warn", "ws 方法 %s 无可用 id，跳过应答", method)
		return ""
	}
	h.logf("info", "ws 应答业务调用 %s（id %s → %s）", method, string(id), neg)
	res := h.resultFor(method, args, corr)
	if h.log != nil {
		h.logf("debug", "ws result %s = %s", method, clip(string(res), 300))
	}
	// 带 CorrelationId 的请求（waitForPush）必须把同一个值回显到 metadata 对象里，
	// 前端 handleReturn 才会把应答与挂起请求对上。
	meta := "{}"
	if corr != "" {
		meta = fmt.Sprintf(`{"CorrelationId":%q}`, corr)
	}
	return fmt.Sprintf(`[%s,%s,true,%s]`, neg, meta, string(res))
}

// negateID 把请求 id 变成负数文本，非数字 id 返回 false。
func negateID(id json.RawMessage) (string, bool) {
	s := strings.TrimSpace(string(id))
	if s == "" || s == "null" {
		return "", false
	}
	if strings.HasPrefix(s, "-") {
		return s[1:], true
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return "", false
		}
	}
	return "-" + s, true
}

// acceptedFrame 构造 ConnectionAccepted 推送。
//
// 字段来自前端 setInitialState（main.js 1:2991674）与 makeAccountData 的实际引用：
//
//	t.Account.{AccountId,Origin,OriginType,PartnerId,IsInternalUser,IsPCBangUser,IsPlusAccount,SteamCurrencyCode,PcbangAuthenticator}
//	t.Profile.{Nickname,InviteAllow,IsOffline} / t.IsStreamerModeOn / t.BroOnlineServices
//	t.LobbyAppConfig.SESSION_ID / t.StandaloneData.{StandaloneProxyUri,StandaloneMatchIdSuffix}
//	t.ErrorTrackingInfo.BifrostToken / t.ZkLoginToken / t.PlayingGame
//
// 少一个就抛 TypeError，前端停在「已连接。正在等待响应…」。
func (h *host) acceptedFrame() string {
	corr := h.newCorr()
	data := map[string]any{
		"Account": map[string]any{
			"AccountId":           h.accountID,
			"AccountName":         "local",
			"Origin":              "steam",
			"OriginType":          2,
			"PartnerId":           "",
			"IsInternalUser":      false,
			"IsPCBangUser":        false,
			"IsPlusAccount":       false,
			"SteamCurrencyCode":   "CNY",
			"PcbangAuthenticator": "",
		},
		"Profile": map[string]any{
			"Nickname":         h.nickname,
			"AccountId":        h.accountID,
			"OriginType":       2,
			"InviteAllow":      3,
			"IsOffline":        false,
			"IsStreamerModeOn": false,
		},
		"IsStreamerModeOn":  false,
		"BroOnlineServices": map[string]any{"SurvivalMasteryOff": true},
		"StandaloneData": map[string]any{
			"StandaloneProxyUri":      "",
			"StandaloneMatchIdSuffix": "",
		},
		"LobbyAppConfig": map[string]any{
			"SESSION_ID": "repubg-local-session",
		},
		"ErrorTrackingInfo": map[string]any{
			"BifrostToken": "",
		},
		"ZkLoginToken": "repubg-local-zk-0123456789abcdef0123456789abcdef",
		"PlayingGame":  nil,
		"Pgt":          "",
		"VivoxData": map[string]any{
			"VivoxServerUrl": "",
			"VivoxDomain":    "",
			"VivoxIssuer":    "",
		},
	}
	raw, _ := json.Marshal(data)
	return fmt.Sprintf(`[0,%q,"UserProxyApi","ConnectionAccepted",%d,%s]`, corr, h.accountID, string(raw))
}

// wsWrite 发一个未加掩码的帧（服务端帧不带掩码）。
func wsWrite(w io.Writer, opcode byte, payload []byte) error {
	head := []byte{0x80 | opcode}
	n := len(payload)
	switch {
	case n < 126:
		head = append(head, byte(n))
	case n <= 0xFFFF:
		head = append(head, 126, byte(n>>8), byte(n))
	default:
		head = append(head, 127)
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(n))
		head = append(head, ext[:]...)
	}
	if _, err := w.Write(head); err != nil {
		return err
	}
	_, err := w.Write(payload)
	return err
}
