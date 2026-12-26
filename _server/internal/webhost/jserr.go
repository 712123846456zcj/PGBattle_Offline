package webhost

import (
	"net/http"
	"strings"
)

// 1x1 透明 GIF：前端用 new Image().src 打点，服务端只要 200 + 图片即可，
// 这样不受 CORS 限制（页面来自 prod-live-front，我们的站点在 127.0.0.1:9999）。
var pixelGIF = []byte{
	0x47, 0x49, 0x46, 0x38, 0x39, 0x61, 0x01, 0x00, 0x01, 0x00,
	0x80, 0x00, 0x00, 0x00, 0x00, 0x00, 0xff, 0xff, 0xff, 0x21,
	0xf9, 0x04, 0x01, 0x00, 0x00, 0x00, 0x00, 0x2c, 0x00, 0x00,
	0x00, 0x00, 0x01, 0x00, 0x01, 0x00, 0x00, 0x02, 0x02, 0x44,
	0x01, 0x00, 0x3b,
}

// serveJSErr 接收前端 JS 异常上报，写进服务端日志。
//
// 前端注入的代码见 web/front/app/pc-2611-163/index.html 顶部：
//
//	new Image().src = "http://127.0.0.1:9999/__repubg/jserr?k=error&m=...&s=...&l=...&c=...&t=..."
func (h *host) serveJSErr(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	k := q.Get("k")
	m := q.Get("m")
	s := q.Get("s")
	line := q.Get("l")
	col := q.Get("c")
	t := q.Get("t")
	h.logf("warn", "FE-JS %s | %s @ %s:%s:%s | %s", k, clip(m, 500), s, line, col, clip(t, 900))
	if extra := q.Get("x"); extra != "" {
		h.logf("warn", "FE-JS extra %s", clip(extra, 900))
	}
	w.Header().Set("Content-Type", "image/gif")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	_, _ = w.Write(pixelGIF)
}

// 便于日志里区分上报来源（暂未使用，留作后续细分）。
var _ = strings.TrimSpace
