package webhost

// 命令通道：让服务端（或 GM 页面）能命令游戏内的 Bro 页面去调用原生桥接口。
//
// 用法：
//
//	POST /__repubg/cmd   {"cmd":"offline"}                      → FEToUnrealApi.runOfflineMode("pobg")（仅显式配置启用）
//	POST /__repubg/cmd   {"cmd":"join", "address":"127.0.0.1:7777",
//	                      "key":"<hex32>", "serverIV":"<hex16>", "clientIV":"<hex16>",
//	                      "sessionId":"...", "zkToken":"...", "modeName":"official"}
//	GET  /__repubg/cmd                                          → 取出并清空待执行命令
//
// 页面侧每 2 秒轮询一次 GET；这样不用改客户端、也不用重启游戏就能触发。
// 只允许本机来源，避免站点被外部触发。

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"sync"
)

type bridgeCmd struct {
	Cmd            string `json:"cmd"`
	Address        string `json:"address,omitempty"`
	Key            string `json:"key,omitempty"`
	ServerIV       string `json:"serverIV,omitempty"`
	ClientIV       string `json:"clientIV,omitempty"`
	SessionID      string `json:"sessionId,omitempty"`
	ZkToken        string `json:"zkToken,omitempty"`
	ModeName       string `json:"modeName,omitempty"`
	SceneName      string `json:"sceneName,omitempty"`
	Extra          string `json:"extra,omitempty"`
	Browser        string `json:"browser,omitempty"`
	Seq            int    `json:"seq,omitempty"`
	CommandTimeout int    `json:"timeoutMs,omitempty"`
}

type cmdBox struct {
	mu   sync.Mutex
	last *bridgeCmd
	seq  int
}

func (c *cmdBox) put(cmd *bridgeCmd) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seq++
	cmd.Seq = c.seq
	c.last = cmd
	return c.seq
}

func (c *cmdBox) take() *bridgeCmd {
	c.mu.Lock()
	defer c.mu.Unlock()
	cmd := c.last
	c.last = nil
	return cmd
}

func isLocalRequest(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	return ip != nil && (ip.IsLoopback() || ip.IsPrivate())
}

// Bridge 是命令通道的外部句柄，GM 页面通过它把命令塞给游戏内页面。
type Bridge struct {
	h *host
}

// Enqueue 压入一条桥命令并返回序号。字段与 bridgeCmd 的 json tag 一致。
func (b Bridge) Enqueue(cmd map[string]any) (int, error) {
	if b.h == nil {
		return 0, fmt.Errorf("命令通道未初始化")
	}
	raw, err := json.Marshal(cmd)
	if err != nil {
		return 0, err
	}
	var c bridgeCmd
	if err := json.Unmarshal(raw, &c); err != nil {
		return 0, err
	}
	if c.Cmd == "" {
		return 0, fmt.Errorf("缺少 cmd")
	}
	seq := b.h.cmds.put(&c)
	b.h.log.Infof("桥命令入队 %s (seq %d, 来自 GM)", c.Cmd, seq)
	return seq, nil
}

// DrawMode 读当前 GM 总抽取模式、指定物品 id 与出金率（给 httpapi 的卡池配置侧边栏用）。
func (b Bridge) DrawMode() (string, string, float64) {
	if b.h == nil {
		return "default", "", 0
	}
	return b.h.DrawMode()
}

// SetDrawMode 设置 GM 总抽取模式（default / randomgold / specificgold + target）与出金率。
func (b Bridge) SetDrawMode(mode, target string, goldRate float64) error {
	if b.h == nil {
		return fmt.Errorf("命令通道未初始化")
	}
	return b.h.SetDrawMode(mode, target, goldRate)
}

// serveCmd 处理命令通道。GET 取命令，POST 压命令。
func (h *host) serveCmd(w http.ResponseWriter, r *http.Request) {
	if !isLocalRequest(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "local only"})
		return
	}
	switch r.Method {
	case http.MethodGet:
		cmd := h.cmds.take()
		if cmd == nil {
			writeJSON(w, http.StatusOK, map[string]any{"cmd": ""})
			return
		}
		h.log.Infof("桥命令下发 %s", cmd.Cmd)
		writeJSON(w, http.StatusOK, cmd)
	case http.MethodPost:
		var cmd bridgeCmd
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&cmd); err != nil || cmd.Cmd == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json"})
			return
		}
		seq := h.cmds.put(&cmd)
		h.log.Infof("桥命令入队 %s (seq %d)", cmd.Cmd, seq)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "seq": seq})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false})
	}
}
