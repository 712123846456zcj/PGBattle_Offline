package webhost

import (
	"context"
	"encoding/json"
	"net"
	"strconv"
	"strings"
	"time"
)

const (
	casualAllocationTimeout = 30 * time.Second
	nativeDelivery          = "native-startgame"
)

// CasualRuntime provisions a native room for the supplied server-owned roster.
// Return only once the native game server can accept the issued session. The
// independent matchd HTTP arena is not a CasualRuntime. Honor ctx while
// allocating, but do not tie an already returned room's lifetime to ctx.
type CasualRuntime interface {
	AllocateCasual(ctx context.Context, plan MatchRecord) (CasualAdmission, error)
}

// CasualAdmission belongs to the runtime after the lobby delivers it. The
// runtime must expire unclaimed admissions. Release is called on abandoned
// allocations (including late or invalid replies) and should be idempotent.
// These are values issued by the runtime, never synthesized by the lobby.
type CasualAdmission struct {
	MatchID, MapName, PartyType string
	Address, SessionID, Token   string
	UDP                         UDPSettings
	ExpiresAt                   time.Time
	Release                     func()
}

type UDPSettings struct {
	Key, ServerIV, ClientIV string
}

func (a CasualAdmission) valid(plan MatchRecord, now time.Time) bool {
	host, port, err := net.SplitHostPort(a.Address)
	p, portErr := strconv.ParseUint(port, 10, 16)
	return err == nil && net.ParseIP(host) != nil && portErr == nil && p > 0 &&
		a.MatchID == plan.MatchID && a.MapName == plan.MapName && a.PartyType == plan.PartyType &&
		// The client schedules joinToDedicatedServer 500ms after receiving the frame.
		a.ExpiresAt.After(now.Add(time.Second)) && strings.TrimSpace(a.SessionID) != "" &&
		strings.TrimSpace(a.Token) != "" && a.UDP.Key != "" && a.UDP.ServerIV != "" && a.UDP.ClientIV != "" && a.Release != nil
}

// Called under mmu. The timeout fires even if an adapter doesn't return.
func (h *host) beginCasualLocked(attempt uint64) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), casualAllocationTimeout)
	h.mm.cancel = cancel
	context.AfterFunc(ctx, func() {
		if ctx.Err() != context.DeadlineExceeded {
			return
		}
		h.mmu.Lock()
		if !h.pendingCasualLocked(attempt) {
			h.mmu.Unlock()
			return
		}
		h.clearMatchLocked()
		h.mmu.Unlock()
		h.logf("warn", "休闲匹配 %d 超时：原生运行端未就绪", attempt)
		h.invalidate("client.match", "", "")
	})
	return ctx
}

func (h *host) nativeAdmissionDeliveredLocked() bool {
	return h.mm.state == matchGaming && h.mm.current != nil && h.mm.current.Delivered == nativeDelivery
}

func (h *host) pendingCasualLocked(attempt uint64) bool {
	return h.mm.state == matchMatching && h.mm.attempt == attempt && h.mm.cancel != nil
}

func (h *host) allocateCasual(ctx context.Context, attempt uint64, ticket json.RawMessage, plan MatchRecord) {
	if ctx.Err() != nil {
		return
	}
	// Don't let adapter-side roster changes mutate the lobby's record.
	request := plan
	request.Bots = append([]BotMember(nil), plan.Bots...)
	a, err := h.casualRuntime.AllocateCasual(ctx, request)
	delivered := false
	defer func() {
		if !delivered && a.Release != nil {
			a.Release()
		}
	}()

	h.mmu.Lock()
	if !h.pendingCasualLocked(attempt) || ctx.Err() != nil {
		h.mmu.Unlock()
		return
	}
	if err == nil && a.valid(plan, time.Now()) {
		// Serialize delivery with cancel/requeue: before this point cancellation
		// wins; after a successful write the runtime owns the issued session.
		delivered = h.push("StartGameConfirmed", "", a.SessionID, plan.ModeName,
			a.Address, a.UDP, a.Token, []any{}, ticket)
	}
	if !delivered {
		h.clearMatchLocked()
		h.mmu.Unlock()
		h.logf("warn", "休闲匹配 %d 未交付：原生运行端分配失败、回执无效或大厅已断开", attempt)
		h.invalidate("client.match", "", "")
		return
	}
	h.mm.cancel()
	h.mm.cancel = nil
	plan.Delivered, plan.StartedAt = nativeDelivery, time.Now()
	h.mm.state, h.mm.since, h.mm.current = matchGaming, plan.StartedAt, &plan
	h.mmu.Unlock()
	h.logf("info", "休闲匹配 %s 已向大厅交付进场信息（不代表客户端已进图）", plan.MatchID)
	h.recordMatch(&plan)
	h.invalidate("client.match", "", "")
}
