package main

import (
	"fmt"

	"repubg.local/server/internal/nativecontrol"
	"repubg.local/server/internal/webhost"
)

func newCasualRuntime(origin string) (webhost.CasualRuntime, error) {
	if origin == "" {
		return nil, nil
	}
	rt, err := nativecontrol.New(origin)
	if err != nil {
		return nil, fmt.Errorf("match.casual_runtime_url: %w", err)
	}
	return rt, nil
}
