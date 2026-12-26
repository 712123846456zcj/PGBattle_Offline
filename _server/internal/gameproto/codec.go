// Package gameproto 是自建传输层的编解码脚手架：
//
//	[len:uint16 LE][opcode:uint16 LE][flags:uint8][body]
//
// len 只统计 opcode+flags+body（即后续字节数），不包含 len 自身。
// 注意：这不是 PUBG 线上真实封包格式，只是服务端在摸清真实协议前的实验通道；
// 真实结构确认后应新增 codec（如 tsl_codec.go）并在此包内保留旧实现以便对照。
package gameproto

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
)

const (
	LenSize    = 2
	HeaderSize = 5 // len + opcode + flags
	MinFrame   = 3 // opcode + flags
	MaxBody    = 1 << 20
)

var (
	ErrShortFrame = errors.New("帧长度不足")
	ErrFrameBig   = errors.New("帧超过上限")
	ErrNoReader   = errors.New("reader 为空")
)

type Frame struct {
	Opcode uint16
	Flags  uint8
	Body   []byte
}

func (f *Frame) String() string {
	return fmt.Sprintf("frame{op=0x%04X flags=0x%02X body=%dB}", f.Opcode, f.Flags, len(f.Body))
}

// ReadFrame 读取一个完整帧；对端关闭返回 io.EOF。
func ReadFrame(r io.Reader, maxBody int) (*Frame, error) {
	if r == nil {
		return nil, ErrNoReader
	}
	if maxBody <= 0 || maxBody > MaxBody {
		maxBody = MaxBody
	}
	var lb [LenSize]byte
	if _, err := io.ReadFull(r, lb[:]); err != nil {
		return nil, err
	}
	n := int(binary.LittleEndian.Uint16(lb[:]))
	if n < MinFrame {
		return nil, fmt.Errorf("%w: len=%d", ErrShortFrame, n)
	}
	if n > maxBody+MinFrame {
		return nil, fmt.Errorf("%w: len=%d max=%d", ErrFrameBig, n, maxBody+MinFrame)
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	f := &Frame{
		Opcode: binary.LittleEndian.Uint16(buf[0:2]),
		Flags:  buf[2],
	}
	if len(buf) > MinFrame {
		f.Body = buf[MinFrame:]
	}
	return f, nil
}

// WriteFrame 写出一帧。
func WriteFrame(w io.Writer, f *Frame) error {
	if w == nil || f == nil {
		return ErrNoReader
	}
	n := MinFrame + len(f.Body)
	if n > 0xFFFF {
		return fmt.Errorf("%w: %d", ErrFrameBig, n)
	}
	buf := make([]byte, LenSize+n)
	binary.LittleEndian.PutUint16(buf[0:2], uint16(n))
	binary.LittleEndian.PutUint16(buf[2:4], f.Opcode)
	buf[4] = f.Flags
	copy(buf[HeaderSize:], f.Body)
	_, err := w.Write(buf)
	return err
}

// ---- opcode 注册表：给未知名分配可读标签，便于日志归类 ----

var (
	regMu sync.RWMutex
	reg   = map[uint16]string{}
)

// Register 登记 opcode 名称，重复登记以最后一次为准。
func Register(code uint16, name string) {
	regMu.Lock()
	reg[code] = name
	regMu.Unlock()
}

func NameOf(code uint16) string {
	regMu.RLock()
	defer regMu.RUnlock()
	if n, ok := reg[code]; ok {
		return n
	}
	return "unknown"
}

func Known() map[uint16]string {
	regMu.RLock()
	defer regMu.RUnlock()
	out := make(map[uint16]string, len(reg))
	for k, v := range reg {
		out[k] = v
	}
	return out
}

// HexDump 返回最多 max 字节的十六进制视图，超长时标注剩余字节数。
func HexDump(b []byte, max int) string {
	if len(b) == 0 {
		return ""
	}
	if max <= 0 {
		max = 256
	}
	show := b
	truncated := 0
	if len(show) > max {
		truncated = len(show) - max
		show = show[:max]
	}
	var sb strings.Builder
	sb.WriteString(hex.EncodeToString(show))
	sb.WriteString(" | ")
	for _, c := range show {
		if c >= 0x20 && c < 0x7F {
			sb.WriteByte(c)
		} else {
			sb.WriteByte('.')
		}
	}
	if truncated > 0 {
		fmt.Fprintf(&sb, " | +%d B", truncated)
	}
	return sb.String()
}
