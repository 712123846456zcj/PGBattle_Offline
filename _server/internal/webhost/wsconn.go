package webhost

import (
	"encoding/json"
	"net"
	"sync"
	"time"
)

// wsConn 是一条已建立的 Web 客户端连接（大厅页面只有一条，但可能重连）。
// 写操作必须持锁：心跳/应答/服务端主动推送共用同一个 conn。
type wsConn struct {
	conn net.Conn
	mu   sync.Mutex
}

func (c *wsConn) write(opcode byte, payload []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.conn.SetWriteDeadline(time.Now().Add(2 * time.Second)); err != nil {
		return err
	}
	defer c.conn.SetWriteDeadline(time.Time{})
	return wsWrite(c.conn, opcode, payload)
}

func (h *host) addConn(c *wsConn) {
	h.cmu.Lock()
	if h.conns == nil {
		h.conns = map[*wsConn]bool{}
	}
	h.conns[c] = true
	h.cmu.Unlock()
}

func (h *host) delConn(c *wsConn) {
	h.cmu.Lock()
	delete(h.conns, c)
	empty := len(h.conns) == 0
	h.cmu.Unlock()
	if empty {
		h.mmu.Lock()
		if (h.mm.cancel != nil || h.nativeAdmissionDeliveredLocked()) && !h.hasConn() {
			h.clearMatchLocked()
		}
		h.mmu.Unlock()
	}
}

// voidCallFrame 构造一条服务端 → 前端的推送帧（void call）：
//
//	[0, {"CorrelationId": "<id>"} | {}, "UserProxyApi", "<Method>", <param...>]
//
// 参数个数必须与该方法的参数名表（main.js 里的 Ec/Hg6）严格相等，
// 否则前端会以 "Invalid void call message" 丢弃整条推送。
func voidCallFrame(method, corr string, params ...any) []byte {
	meta := map[string]any{}
	if corr != "" {
		meta["CorrelationId"] = corr
	}
	arr := make([]any, 0, 4+len(params))
	arr = append(arr, 0, meta, "UserProxyApi", method)
	arr = append(arr, params...)
	raw, _ := json.Marshal(arr)
	return raw
}

// push 向所有已连接的大厅页推送一条 void call。
// corr 非空时携带 CorrelationId，用于命中 waitForPush 的挂起请求。
func (h *host) push(method, corr string, params ...any) bool {
	raw := voidCallFrame(method, corr, params...)
	h.cmu.Lock()
	conns := make([]*wsConn, 0, len(h.conns))
	for c := range h.conns {
		conns = append(conns, c)
	}
	h.cmu.Unlock()
	if len(conns) == 0 {
		h.logf("warn", "推送 %s 丢弃：当前没有已连接的大厅页", method)
		return false
	}
	okAny := false
	for _, c := range conns {
		if err := c.write(0x1, raw); err != nil {
			h.logf("warn", "推送 %s 失败: %v", method, err)
			continue
		}
		okAny = true
	}
	if method == "StartGameConfirmed" {
		// Admission data belongs in the frame, not in persistent logs.
		h.logf("info", "推送 %s sent=%t", method, okAny)
	} else {
		h.logf("info", "推送 %s corr=%s -> %s", method, corr, clip(string(raw), 420))
	}
	return okAny
}

// invalidate 推送一条 Invalidate(domain, infoType, infoArg)，让前端重拉某类数据。
//
// 前端 handleInvalidateEvent 的 domain 分支（main.js 1:3378863）：
//
//	client.match      → 重拉 GetUserMatchingInfo
//	client.inventory  → 全量重拉 GetInventory
//	client.game       → 重拉 GetOpenGameInfo
//	client.salesitemdata → 重拉 SalesItemDynamicDatas / StepUps
func (h *host) invalidate(domain, infoType, infoArg string) {
	h.push("Invalidate", "", domain, infoType, infoArg)
}

func (h *host) hasConn() bool {
	h.cmu.Lock()
	defer h.cmu.Unlock()
	return len(h.conns) > 0
}
