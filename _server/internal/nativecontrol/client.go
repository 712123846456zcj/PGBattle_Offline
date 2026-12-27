// Package nativecontrol speaks the project's local room-allocation HTTP API.
// It does not implement the game's transport, map loading, or replication.
package nativecontrol

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"sync"
	"time"

	"repubg.local/server/internal/webhost"
)

const protocol = "2611.1.2.11"
const cleanupTimeout = 2 * time.Second
const maxReplyBytes = 16 << 10

var matchIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// Client talks only to the configured numeric loopback address. This control
// channel is distinct from the game endpoint handed to the original client.
type Client struct {
	origin url.URL
	http   *http.Client
}

var _ webhost.CasualRuntime = (*Client)(nil)

func New(origin string) (*Client, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Fragment != "" || u.RawFragment != "" ||
		u.RawQuery != "" || u.ForceQuery || u.RawPath != "" || (u.Path != "" && u.Path != "/") || !loopbackEndpoint(u.Host) {
		return nil, errors.New("expected a numeric loopback HTTP origin with an explicit port (e.g. http://127.0.0.1:28162)")
	}
	dial := &net.Dialer{Timeout: 2 * time.Second}
	return &Client{origin: *u, http: &http.Client{
		Transport:     &http.Transport{DialContext: dial.DialContext, IdleConnTimeout: 30 * time.Second},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Timeout:       30 * time.Second,
	}}, nil
}

func loopbackEndpoint(addr string) bool {
	host, port, err := net.SplitHostPort(addr)
	n, portErr := strconv.ParseUint(port, 10, 16)
	return err == nil && net.ParseIP(host).IsLoopback() && portErr == nil && n > 0
}

type allocationRequest struct {
	Protocol string              `json:"protocol"`
	Plan     webhost.MatchRecord `json:"plan"`
}

type roomReply struct {
	Protocol  string              `json:"protocol"`
	State     string              `json:"state"`
	MatchID   string              `json:"matchId"`
	MapName   string              `json:"mapName"`
	PartyType string              `json:"partyType"`
	Address   string              `json:"address"`
	SessionID string              `json:"sessionId"`
	Token     string              `json:"token"`
	UDP       webhost.UDPSettings `json:"udp"`
	ExpiresAt time.Time           `json:"expiresAt"`
}

// AllocateCasual asks the provider to provision under the lobby's ID. A failed
// request may have reached the provider; cleanup uses that same ID, never one
// taken from an untrusted reply. DELETE must be safe before PUT finishes.
func (c *Client) AllocateCasual(ctx context.Context, plan webhost.MatchRecord) (webhost.CasualAdmission, error) {
	var none webhost.CasualAdmission
	if err := ctx.Err(); err != nil {
		return none, err
	}
	if !matchIDPattern.MatchString(plan.MatchID) {
		return none, errors.New("invalid match ID")
	}
	endpoint := c.origin
	endpoint.Path = "/v1/rooms/" + plan.MatchID
	body, err := json.Marshal(allocationRequest{Protocol: protocol, Plan: plan})
	if err != nil {
		return none, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, endpoint.String(), bytes.NewReader(body))
	if err != nil {
		return none, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	var once sync.Once
	release := func() { once.Do(func() { c.release(endpoint.String()) }) }
	var resolved bool
	defer func() {
		if !resolved {
			release()
		}
	}()

	r, err := c.http.Do(req)
	if err != nil {
		return none, fmt.Errorf("native room allocation: %w", err)
	}
	defer r.Body.Close()
	if r.StatusCode != http.StatusCreated && r.StatusCode != http.StatusOK {
		return none, fmt.Errorf("native room allocation returned HTTP %d", r.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, maxReplyBytes+1))
	if err != nil || len(data) > maxReplyBytes {
		return none, errors.New("unreadable or oversized native room reply")
	}
	var a roomReply
	if err := json.Unmarshal(data, &a); err != nil {
		return none, errors.New("invalid native room reply")
	}
	if a.Protocol != protocol || a.State != "ready" || a.MatchID != plan.MatchID || a.MapName != plan.MapName ||
		a.PartyType != plan.PartyType || !loopbackEndpoint(a.Address) {
		return none, errors.New("native room reply does not confirm the requested ready local room")
	}
	if err := ctx.Err(); err != nil {
		return none, err
	}
	resolved = true
	return webhost.CasualAdmission{
		MatchID: a.MatchID, MapName: a.MapName, PartyType: a.PartyType,
		Address: a.Address, SessionID: a.SessionID, Token: a.Token, UDP: a.UDP,
		ExpiresAt: a.ExpiresAt, Release: release,
	}, nil
}

func (c *Client) release(endpoint string) {
	ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
	defer cancel()
	// endpoint is already parsed and validated by New and the match ID check.
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, endpoint, nil)
	if err != nil {
		return
	}
	r, err := c.http.Do(req)
	if err != nil {
		return
	}
	r.Body.Close()
	// Best effort: even on a lost DELETE the provider must expire unclaimed rooms.
}
