package nativecontrol

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"

	"repubg.local/server/internal/webhost"
)

// NewProcessProvider supervises one foreground executable per allocated room.
// The executable is operator-configured, never supplied by HTTP callers.
func NewProcessProvider(exe string, args ...string) (*Provider, error) {
	if exe == "" || !filepath.IsAbs(exe) {
		return nil, errors.New("worker must be an absolute executable path")
	}
	st, err := os.Stat(exe)
	if err != nil || !st.Mode().IsRegular() {
		return nil, errors.New("worker executable not found")
	}
	return newProvider(processRunner(exe, append([]string(nil), args...))), nil
}

type workerEvent struct {
	Event string     `json:"event"`
	Room  *roomReply `json:"room,omitempty"`
}

func processRunner(exe string, args []string) runner {
	return func(ctx context.Context, plan webhost.MatchRecord, ready func(roomReply) bool, claimed func() bool) error {
		body, err := json.Marshal(allocationRequest{Protocol: protocol, Plan: plan})
		if err != nil {
			return err
		}
		cmd := exec.CommandContext(ctx, exe, args...)
		cmd.Dir = filepath.Dir(exe)
		cmd.Stdin = bytes.NewReader(append(body, '\n'))
		out, err := cmd.StdoutPipe()
		if err != nil {
			return err
		}
		if err := cmd.Start(); err != nil {
			return err
		}
		// stdout is a machine-only control stream. Do not log session data or relay
		// it to the caller except as the validated room admission.
		defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
		sc := bufio.NewScanner(out)
		sc.Buffer(make([]byte, 4096), maxReplyBytes)
		for sc.Scan() {
			var event workerEvent
			if err := json.Unmarshal(sc.Bytes(), &event); err != nil {
				return errors.New("invalid worker event")
			}
			switch event.Event {
			case "ready":
				if event.Room == nil || !ready(*event.Room) {
					return errors.New("invalid worker readiness")
				}
			case "claimed":
				if event.Room != nil || !claimed() {
					return errors.New("invalid worker claim")
				}
			default:
				return errors.New("unexpected worker event")
			}
		}
		return io.EOF
	}
}
