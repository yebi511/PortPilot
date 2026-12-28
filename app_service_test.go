package main

import "testing"

func TestInitializeEmitsApplicationSnapshot(t *testing.T) {
	var emitted ApplicationInfo
	calls := 0
	service := AppService{emitReady: func(info ApplicationInfo) {
		emitted = info
		calls++
	}}
	info := service.Initialize()
	if info.Name != "PortPilot" || info.Version == "" {
		t.Fatalf("unexpected application info: %+v", info)
	}
	if emitted != info || calls != 1 {
		t.Fatalf("expected one ready event containing %+v, got %+v (%d events)", info, emitted, calls)
	}
}
