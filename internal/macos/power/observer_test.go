package power

import (
	"testing"
	"time"
)

func TestWorkspacePowerNotifications(t *testing.T) {
	events := make(chan bool, 2)
	observer, err := Start(func(sleeping bool) { events <- sleeping })
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close()
	for _, expected := range []bool{true, false} {
		postNotification(expected)
		select {
		case value := <-events:
			if value != expected {
				t.Fatalf("notification %v, wanted %v", value, expected)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("workspace power notification was not delivered")
		}
	}
}
