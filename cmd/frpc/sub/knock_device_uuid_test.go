package sub

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestPersistentKnockDeviceUUID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "device-uuid")
	values := make(chan string, 8)
	var workers sync.WaitGroup
	for range cap(values) {
		workers.Go(func() {
			value, err := ensureKnockDeviceUUID(path)
			if err != nil {
				t.Error(err)
			}
			values <- value
		})
	}
	workers.Wait()
	close(values)
	first := <-values
	for value := range values {
		if value != first {
			t.Fatalf("concurrent initialization assigned different IDs: %q and %q", first, value)
		}
	}
	if next, err := ensureKnockDeviceUUID(path); err != nil || next != first {
		t.Fatalf("restart changed the device UUID: %q, %v", next, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if next, err := ensureKnockDeviceUUID(path); err != nil || next == first || next == "" {
		t.Fatalf("missing device UUID was not regenerated: %q, %v", next, err)
	}
}
