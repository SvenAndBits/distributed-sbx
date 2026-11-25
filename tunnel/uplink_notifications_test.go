package tunnel

import "testing"

func TestConnectionChangesBroadcastAndUnsubscribe(t *testing.T) {
	var up Uplink
	var channels []<-chan struct{}
	var stops []func()
	for range 7 {
		ch, stop := up.SubscribeConnectionChanges()
		channels = append(channels, ch)
		stops = append(stops, stop)
	}
	for range 3 {
		up.changed()
		up.changed() // Coalescing is independent for each subscriber.
		for i, ch := range channels {
			select {
			case <-ch:
			default:
				t.Fatalf("subscriber %d lost broadcast", i)
			}
			select {
			case <-ch:
				t.Fatalf("subscriber %d did not coalesce", i)
			default:
			}
		}
	}
	for _, stop := range stops {
		stop()
		stop()
	}
	up.changed()
	if len(up.changes) != 0 {
		t.Fatalf("retained %d stopped subscriptions", len(up.changes))
	}
	for _, ch := range channels {
		select {
		case <-ch:
			t.Fatal("unsubscribed worker received a notification")
		default:
		}
	}
}
