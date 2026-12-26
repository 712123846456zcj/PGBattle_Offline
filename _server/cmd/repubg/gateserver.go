package main

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"repubg.local/server/internal/config"
	"repubg.local/server/internal/gameproto"
	"repubg.local/server/internal/logx"
	"repubg.local/server/internal/session"
)

// 脚手架阶段的自定义 opcode 约定（仅用于自建通道，不代表 PUBG 真实封包）。
const (
	opPing     uint16 = 0x0001
	opPong     uint16 = 0x0002
	opHello    uint16 = 0x0100
	opHelloAck uint16 = 0x0101
	opError    uint16 = 0x7F00
)

func registerOpcodes() {
	gameproto.Register(opPing, "ping")
	gameproto.Register(opPong, "pong")
	gameproto.Register(opHello, "hello")
	gameproto.Register(opHelloAck, "hello_ack")
	gameproto.Register(opError, "error")
}

// gate 是客户端协议入口：目前只做连接接纳、帧解码与心跳，真实握手逻辑随协议库逐步替换。
type gate struct {
	cfg  *config.Config
	log  *logx.Logger
	sm   *session.Manager
	ver  string
	sem  chan struct{}
	wg   sync.WaitGroup
	maxB int
}

func newGate(cfg *config.Config, log *logx.Logger, sm *session.Manager, ver string) *gate {
	maxC := cfg.Server.MaxConns
	if maxC <= 0 {
		maxC = 128
	}
	return &gate{
		cfg:  cfg,
		log:  log,
		sm:   sm,
		ver:  ver,
		sem:  make(chan struct{}, maxC),
		maxB: cfg.Server.MaxFrameBytes,
	}
}

func (g *gate) serve(ctx context.Context, ln net.Listener) error {
	g.log.Infof("game 监听 %s（上限 %d 连接）", ln.Addr(), cap(g.sem))
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	for {
		nc, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				g.wg.Wait()
				return nil
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			return err
		}
		select {
		case g.sem <- struct{}{}:
		default:
			g.log.Warnf("连接数已满，拒绝 %s", nc.RemoteAddr())
			_ = nc.Close()
			continue
		}
		g.wg.Add(1)
		go func() {
			defer g.wg.Done()
			defer func() { <-g.sem }()
			g.handle(ctx, nc)
		}()
	}
}

func (g *gate) handle(ctx context.Context, nc net.Conn) {
	c := g.sm.Add(nc)
	defer func() {
		g.sm.Remove(c.ID)
		_ = nc.Close()
	}()
	g.log.Infof("conn#%d 接入 %s", c.ID, c.Remote)

	br := bufio.NewReaderSize(nc, 16<<10)
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		_ = nc.SetReadDeadline(time.Now().Add(g.cfg.ReadTimeout()))
		f, err := gameproto.ReadFrame(br, g.maxB)
		if err != nil {
			if errors.Is(err, io.EOF) {
				g.log.Debugf("conn#%d 对端关闭", c.ID)
			} else {
				g.log.Debugf("conn#%d 读帧结束: %v", c.ID, err)
			}
			return
		}
		g.onFrame(c, nc, f)
	}
}

func (g *gate) onFrame(c *session.Conn, nc net.Conn, f *gameproto.Frame) {
	if g.cfg.Enabled("hex_trace") {
		g.log.Debugf("conn#%d <- %s %s", c.ID, gameproto.NameOf(f.Opcode), frameSummary(f))
	}
	switch f.Opcode {
	case opPing:
		g.reply(nc, opPong, f.Body)
	case opHello:
		body := make([]byte, 4+len(g.ver))
		binary.LittleEndian.PutUint32(body, uint32(len(g.ver)))
		copy(body[4:], g.ver)
		g.reply(nc, opHelloAck, body)
		c.Note("hello")
	default:
		g.log.Warnf("conn#%d 未处理 opcode=0x%04X body=%dB", c.ID, f.Opcode, len(f.Body))
		g.reply(nc, opError, []byte("unknown opcode"))
	}
}

func (g *gate) reply(nc net.Conn, opcode uint16, body []byte) {
	f := &gameproto.Frame{Opcode: opcode, Body: body}
	_ = nc.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if err := gameproto.WriteFrame(nc, f); err != nil {
		g.log.Warnf("回包失败 op=0x%04X: %v", opcode, err)
	}
}

func frameSummary(f *gameproto.Frame) string {
	if len(f.Body) == 0 {
		return "empty"
	}
	return gameproto.HexDump(f.Body, 48)
}
