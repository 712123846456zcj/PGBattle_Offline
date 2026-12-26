package webhost

import (
	"encoding/json"
	"io"
	"net/http"
)

// servePush 是本地调试用的「向大厅页主动推一帧」通道（仅 loopback / 私网可用）。
//
//	POST /__repubg/push
//	{"method":"Invalidate","correlationId":"","params":["client.match","",""]}
//
// 前端零轮询也会立即收到一条 void call 帧（与游戏内服务端推送同形）。
// 主要用途：刷页面（Invalidate client.itself）、让前端重拉库存/匹配/大厅数据、
// 或者在排查渲染链路时给前端补发某条推送。
func (h *host) servePush(w http.ResponseWriter, r *http.Request) {
	if !isLocalRequest(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "local only"})
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST only"})
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	var req struct {
		Method        string            `json:"method"`
		CorrelationId string            `json:"correlationId"`
		Params        []json.RawMessage `json:"params"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "bad json: " + err.Error()})
		return
	}
	if !validName(req.Method) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "bad method name"})
		return
	}
	params := make([]any, 0, len(req.Params))
	for _, p := range req.Params {
		params = append(params, p)
	}
	ok := h.push(req.Method, req.CorrelationId, params...)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        ok,
		"method":    req.Method,
		"conns":     h.connCount(),
		"paramCnt":  len(params),
		"hasConn":   h.hasConn(),
		"debugInfo": "push enqueued",
	})
}

func (h *host) connCount() int {
	h.cmu.Lock()
	defer h.cmu.Unlock()
	return len(h.conns)
}
