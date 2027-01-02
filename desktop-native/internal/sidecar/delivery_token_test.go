package sidecar

import (
	"strings"
	"testing"
)

func TestDeliveryControlTokenOnlyForGoSidecar(t *testing.T) {
	t.Setenv("ALMA_DELIVERY_CONTROL_TOKEN", "ambient-must-be-stripped")
	opts := Options{Env: []string{"ALMA_DELIVERY_CONTROL_TOKEN=option-must-be-stripped"}}

	tok := newDeliveryControlToken()
	if len(tok) != 64 {
		t.Fatalf("expected 64-char hex token (256-bit), got len=%d", len(tok))
	}

	// 1. Go sidecar launch receives the generated token.
	goLaunch := &Launch{
		Name:     "alma-server.exe",
		GoServer: true,
		Env:      []string{"ALMA_DELIVERY_CONTROL_TOKEN=" + tok},
	}
	goCmd := command(goLaunch, 23001, opts)
	foundGoTok := ""
	for _, kv := range goCmd.Env {
		if v, ok := strings.CutPrefix(kv, "ALMA_DELIVERY_CONTROL_TOKEN="); ok {
			foundGoTok = v
		}
	}
	if foundGoTok != tok {
		t.Fatalf("Go sidecar missing generated token: got %q want %q", foundGoTok, tok)
	}

	// 2. Node-only launch NEVER receives the ambient, launch or option token.
	nodeLaunch := &Launch{
		Name:     "node.exe",
		Args:     []string{"server.mjs"},
		GoServer: false,
		Env:      []string{"ALMA_DELIVERY_CONTROL_TOKEN=" + tok},
	}
	nodeCmd := command(nodeLaunch, 23001, opts)
	for _, kv := range nodeCmd.Env {
		if strings.HasPrefix(kv, "ALMA_DELIVERY_CONTROL_TOKEN=") {
			t.Fatalf("Node child must never inherit ALMA_DELIVERY_CONTROL_TOKEN: %s", kv)
		}
	}
}
