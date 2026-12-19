package node

import (
	"sync"
	"testing"
)

func TestJobSlotSecondClaimFailsUntilReleased(t *testing.T) {
	var ts JobSlot
	if !ts.TryClaim() {
		t.Fatal("first claim on a free slot was refused")
	}
	if ts.TryClaim() {
		t.Fatal("second claim succeeded while the slot was still busy")
	}
	ts.Release()
	if !ts.TryClaim() {
		t.Fatal("claim after Release was refused")
	}
}

func TestJobSlotReleaseOnAFreeSlotDoesNotPanic(t *testing.T) {
	var ts JobSlot
	ts.Release() // never claimed — must be a harmless no-op
	if !ts.TryClaim() {
		t.Fatal("claim after a no-op Release was refused")
	}
}

// when many jobs claim the slot at once, exactly one wins
func TestJobSlotExactlyOneConcurrentClaimWins(t *testing.T) {
	var ts JobSlot
	var wg sync.WaitGroup
	wins := make(chan bool, 100)

	for range 100 {
		wg.Go(func() {
			wins <- ts.TryClaim()
		})
	}
	wg.Wait()
	close(wins)

	count := 0
	for w := range wins {
		if w {
			count++
		}
	}
	if count != 1 {
		t.Errorf("%d goroutines won the claim, want exactly 1", count)
	}
}
