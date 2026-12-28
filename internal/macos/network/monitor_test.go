package network

import (
	"testing"
	"time"
)

func TestNativePathMonitor(t *testing.T) {
	updates := make(chan bool, 1)
	monitor, err := Start(func(available bool) {
		select {
		case updates <- available:
		default:
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer monitor.Close()
	select {
	case available := <-updates:
		t.Logf("macOS initial network availability: %v", available)
	case <-time.After(5 * time.Second):
		t.Fatal("native network monitor did not report initial path")
	}
}
