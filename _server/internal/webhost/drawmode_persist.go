package webhost

// drawmode_persist.go — GM「总抽取模式」落盘 + 启动加载。
//
// 之前 drawMode/drawTarget 只在内存里，服务端一重启就回到 default，GM 里选的模式丢了。
// 落盘位置：<root 的上一级>/gm-crate-mode.json（root 是 web 目录，文件放在仓库根 serverDone 同级）。
// 每次 SetDrawMode 写盘；启动时 newHost 末尾 loadDrawMode 读回。模式本身仍然即时生效（不用重启）。

import (
	"encoding/json"
	"os"
	"path/filepath"
)

type drawModeFile struct {
	Mode   string `json:"mode"`
	Target string `json:"target"`
}

func (h *host) drawModePath() string {
	return filepath.Join(filepath.Dir(filepath.Clean(h.root)), "gm-crate-mode.json")
}

// loadDrawMode 启动时读回上次保存的抽取模式（读不到就保持 default）。
func (h *host) loadDrawMode() {
	raw, err := os.ReadFile(h.drawModePath())
	if err != nil {
		return
	}
	var f drawModeFile
	if err := json.Unmarshal(raw, &f); err != nil {
		h.logf("warn", "GM 抽取模式文件解析失败: %v", err)
		return
	}
	if f.Mode == "" {
		return
	}
	if err := h.SetDrawMode(f.Mode, f.Target); err == nil {
		h.logf("info", "GM 抽取模式已从文件恢复: %s（%s）", f.Mode, f.Target)
	}
}

// saveDrawMode 把当前模式写盘（best-effort，失败只记日志）。
func (h *host) saveDrawMode() {
	h.rollMu.Lock()
	f := drawModeFile{Mode: h.drawMode, Target: h.drawTarget}
	h.rollMu.Unlock()
	raw, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return
	}
	p := h.drawModePath()
	if err := os.WriteFile(p+".part", raw, 0o644); err != nil {
		h.logf("warn", "GM 抽取模式写盘失败: %v", err)
		return
	}
	_ = os.Rename(p+".part", p)
}
