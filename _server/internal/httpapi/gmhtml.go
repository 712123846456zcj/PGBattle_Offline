package httpapi

import (
	_ "embed"
	"net/http"
)

// gmPageHTML 是 GM 后台单页（侧边栏 + 邮件 + ID 表 + 赛季占位 + 6 语言）。
// 放在 gm_assets/index.html，用 go:embed 打包进二进制，避免运行时依赖文件。
//
//go:embed gm_assets/index.html
var gmPageHTML []byte

// gmPage 返回 GM 后台页面（纯静态 HTML，逻辑全在前端 fetch）。
func (a *api) gmPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(gmPageHTML)
}
