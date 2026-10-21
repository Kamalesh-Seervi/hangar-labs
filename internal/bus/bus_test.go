package bus

import (
	"sync"
	"testing"

	"go.uber.org/goleak"
)

func TestMain(m *testing.M) { goleak.VerifyTestMain(m) }

func TestPublishDeliversInOrderToMatchingSubscribers(t *testing.T) {
	t.Parallel()
	b := New[int]()
	all := b.Subscribe(10, nil)
	even := b.Subscribe(10, func(v int) bool { return v%2 == 0 })
	for i := range 6 {
		b.Publish(i)
	}
	b.Close()

	var gotAll, gotEven []int
	for v := range all.C() {
		gotAll = append(gotAll, v)
	}
	for v := range even.C() {
		gotEven = append(gotEven, v)
	}
	if len(gotAll) != 6 || gotAll[0] != 0 || gotAll[5] != 5 {
		t.Fatalf("all = %v", gotAll)
	}
	if len(gotEven) != 3 || gotEven[2] != 4 {
		t.Fatalf("even = %v", gotEven)
	}
	if b.Published() != 6 {
		t.Fatalf("published = %d", b.Published())
	}
}

func TestSlowSubscriberDropsOldestAndNeverBlocks(t *testing.T) {
	t.Parallel()
	b := New[int]()
	slow := b.Subscribe(3, nil)
	for i := range 10 {
		b.Publish(i) // must not block although nobody reads
	}
	if slow.Dropped() != 7 {
		t.Fatalf("dropped = %d, want 7", slow.Dropped())
	}
	slow.Close()
	var got []int
	for v := range slow.C() {
		got = append(got, v)
	}
	if len(got) != 3 || got[0] != 7 || got[2] != 9 {
		t.Fatalf("a lagging subscriber must keep the newest events, got %v", got)
	}
}

func TestCloseIsIdempotentAndUnsubscribes(t *testing.T) {
	t.Parallel()
	b := New[string]()
	s := b.Subscribe(1, nil)
	if b.Subscribers() != 1 {
		t.Fatal("expected one subscriber")
	}
	s.Close()
	s.Close()
	if b.Subscribers() != 0 {
		t.Fatal("expected no subscribers")
	}
	b.Publish("ignored")
	if _, ok := <-s.C(); ok {
		t.Fatal("channel must be closed")
	}
	b.Close()
	b.Close()
	late := b.Subscribe(1, nil)
	if _, ok := <-late.C(); ok {
		t.Fatal("subscribing to a closed bus must yield a closed channel")
	}
	late.Close()
}

func TestConcurrentPublishSubscribeClose(t *testing.T) {
	t.Parallel()
	b := New[int]()
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for i := range 1000 {
				b.Publish(i)
			}
		})
	}
	for range 4 {
		wg.Go(func() {
			for range 50 {
				s := b.Subscribe(8, nil)
				for range 3 {
					select {
					case <-s.C():
					default:
					}
				}
				s.Close()
			}
		})
	}
	wg.Wait()
	b.Close()
}

func BenchmarkPublishFanOut(b *testing.B) {
	bus := New[int]()
	subs := make([]*Subscription[int], 16)
	for i := range subs {
		subs[i] = bus.Subscribe(1024, nil)
	}
	for b.Loop() {
		bus.Publish(1)
	}
	bus.Close()
}
