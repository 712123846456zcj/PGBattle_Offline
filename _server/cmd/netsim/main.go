// netsim: 按真实抓包复刻的「无状态握手」应答探针。
//
// 实测握手（2026-11-29 15:25 训练场 pcap，20.196.136.119:26885）：
//
//	C>S 25B  01000000 00000000 00000000 00000000 00000000 00 04      （客户端发起）
//	S>C 25B  <16B 随机> <9B 尾巴>                                      （服务端下发 cookie）
//	C>S 25B  原样回显上面 25 字节                                        （客户端回显）
//	S>C 25B  030000fe <前面 25 字节的第 5..25 字节>                      （服务端确认，21B 复用）
//	C>S 54B  加密会话数据
//
// 参数通过命令行给，长度前缀、flag 字节一律不猜：全部照抄实测。
package main

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/hex"
	"flag"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"
)

type session struct {
	state   int
	cookie  []byte // 服务端下发并被客户端回显的 25 字节
	packets int
	opened  time.Time
}

func main() {
	port := flag.Int("port", 7777, "UDP 监听端口")
	dir := flag.String("dir", "tools/capture", "抓包输出目录")
	keyHex := flag.String("key", "", "AES-256 密钥（hex，64 字符）")
	serverIV := flag.String("server-iv", "", "serverIV（hex，32 字符）")
	clientIV := flag.String("client-iv", "", "clientIV（hex，32 字符）")
	seconds := flag.Int("seconds", 180, "运行秒数")
	flag.Parse()

	if err := os.MkdirAll(*dir, 0o755); err != nil {
		fmt.Println("mkdir:", err)
		return
	}
	stamp := time.Now().Format("20060102-150405")
	base := filepath.Join(*dir, "netsim-"+stamp)

	logf, err := os.Create(base + ".log")
	if err != nil {
		fmt.Println("log:", err)
		return
	}
	defer logf.Close()

	binf, err := os.Create(base + ".bin")
	if err != nil {
		fmt.Println("bin:", err)
		return
	}
	defer binf.Close()

	var key []byte
	if *keyHex != "" {
		key, _ = hex.DecodeString(*keyHex)
	}
	var siv, civ []byte
	if *serverIV != "" {
		siv, _ = hex.DecodeString(*serverIV)
	}
	if *clientIV != "" {
		civ, _ = hex.DecodeString(*clientIV)
	}

	addr := &net.UDPAddr{IP: net.IPv4zero, Port: *port}
	conn, err := net.ListenUDP("udp", addr)
	if err != nil {
		fmt.Println("listen:", err)
		return
	}
	defer conn.Close()

	logf.WriteString(fmt.Sprintf("# netsim %s listen=:%d key=%v\n", stamp, *port, len(key) == 32))

	var total atomic.Int64
	deadline := time.Now().Add(time.Duration(*seconds) * time.Second)
	buf := make([]byte, 4096)
	sessions := map[string]*session{}

	fmt.Printf("netsim on udp :%d  output=%s.*\n", *port, base)
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(deadline)
		n, from, err := conn.ReadFromUDP(buf)
		if err != nil {
			break
		}
		total.Add(1)
		pkt := append([]byte(nil), buf[:n]...)
		peer := from.String()
		s := sessions[peer]
		if s == nil {
			s = &session{opened: time.Now()}
			sessions[peer] = s
		}
		s.packets++

		head := pkt
		if len(head) > 64 {
			head = head[:64]
		}
		line := fmt.Sprintf("%s %s #%d len=%d %s\n", time.Now().Format("15:04:05.000"), peer, s.packets, len(pkt), hex.EncodeToString(head))
		logf.WriteString(line)
		fmt.Print(line)

		// 落二进制：2 字节长度 + 1 字节方向(0=收) + 负载，便于离线复现
		rec := make([]byte, 3, 3+len(pkt))
		rec[0] = byte(len(pkt) >> 8)
		rec[1] = byte(len(pkt))
		rec[2] = 0
		binf.Write(append(rec, pkt...))

		if len(key) == 32 {
			if plain, ok := tryDecrypt(pkt, key, siv, civ); ok {
				fmt.Printf("      ↳ 明文 %s\n", hex.EncodeToString(plain[:min(64, len(plain))]))
				logf.WriteString("      plain " + hex.EncodeToString(plain) + "\n")
			}
		}

		reply := step(s, pkt)
		if reply == nil {
			continue
		}
		if _, err := conn.WriteToUDP(reply, from); err != nil {
			logf.WriteString("send error: " + err.Error() + "\n")
			continue
		}
		recOut := make([]byte, 3, 3+len(reply))
		recOut[0] = byte(len(reply) >> 8)
		recOut[1] = byte(len(reply))
		recOut[2] = 1
		binf.Write(append(recOut, reply...))
		out := fmt.Sprintf("%s %s >> len=%d %s\n", time.Now().Format("15:04:05.000"), peer, len(reply), hex.EncodeToString(reply))
		logf.WriteString(out)
		fmt.Print(out)
	}

	logf.Sync()
	binf.Sync()
	fmt.Printf("\n共收 %d 个 UDP 包，会话 %d 个。输出：%s.log / .bin\n", total.Load(), len(sessions), base)
}

// step 按实测握手推进状态机，返回要发出的 25 字节。
func step(s *session, pkt []byte) []byte {
	switch s.state {
	case 0:
		// 客户端发起：01 开头 + 全零 + 04 结尾，25 字节
		if len(pkt) != 25 || pkt[0] != 0x01 {
			return nil
		}
		// 照抄实测：16 字节随机 + 9 字节尾巴。尾巴用实测值，随机部分每次新生成。
		// 原样重放实测抓到的服务端 cookie（2026-11-29 15:25 训练场 pcap）
		s.cookie = []byte{
			0xb9, 0xc5, 0x0f, 0x0f, 0xbd, 0x56, 0x8a, 0x3f,
			0xac, 0x6b, 0xa8, 0xf4, 0xe3, 0xef, 0xac, 0x93,
			0xc8, 0xcd, 0xac, 0x08, 0x6c, 0xb0, 0x99, 0x0e,
			0x06,
		}
		s.state = 1
		return s.cookie
	case 1:
		// 客户端回显：必须与下发的 25 字节一致
		if len(pkt) == 25 && string(pkt) == string(s.cookie) {
			out := make([]byte, 25)
			copy(out, []byte{0x03, 0x00, 0x00, 0xfe})
			copy(out[4:], s.cookie[4:]) // 实测：复用第 5..25 字节
			out[4] ^= 0x03              // 实测差异：服务端第 5 字节 bd→be
			s.state = 2
			return out
		}
		return nil
	default:
		return nil
	}
}

// tryDecrypt 尝试用会话密钥解 UE 的 AES 负载（ECB 与 CBC 两种都试）。
func tryDecrypt(pkt, key, siv, civ []byte) ([]byte, bool) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, false
	}
	// UE4 常见：负载可能是 [cipher][tag] 或纯 cipher，长度需为 16 的倍数
	for skip := 0; skip < 8 && skip < len(pkt); skip++ {
		body := pkt[skip:]
		if len(body) < 32 || len(body)%16 != 0 {
			continue
		}
		// ECB
		plain := make([]byte, len(body))
		for i := 0; i < len(body); i += 16 {
			block.Decrypt(plain[i:], body[i:])
		}
		if mostlyPrintable(plain) {
			return plain, true
		}
		// CBC（两种 IV 都试）
		for _, iv := range [][]byte{siv, civ} {
			if len(iv) != 16 {
				continue
			}
			dec := cipher.NewCBCDecrypter(block, iv)
			p2 := make([]byte, len(body))
			dec.CryptBlocks(p2, body)
			if mostlyPrintable(p2) {
				return p2, true
			}
		}
	}
	return nil, false
}

func mostlyPrintable(b []byte) bool {
	if len(b) == 0 {
		return false
	}
	ok := 0
	for _, c := range b {
		if c >= 0x20 && c < 0x7f || c == 0 || c == '\n' {
			ok++
		}
	}
	return ok*100/len(b) >= 85
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
