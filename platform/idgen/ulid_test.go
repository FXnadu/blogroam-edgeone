package idgen

import (
	"sync"
	"testing"
)

func TestNewShape(t *testing.T) {
	id := New()
	if len(id) != 26 {
		t.Fatalf("len = %d, want 26 (ULID)", len(id))
	}
	for _, c := range id {
		if !isCrockford(byte(c)) {
			t.Fatalf("non-crockford char %q in %q", c, id)
		}
	}
	if id[0] > '7' {
		// 128 位值首 5 位受限（< 8）：首字符应落在 0-7，时间戳合理的粗校验
		t.Fatalf("first char %q out of ULID range", id[0])
	}
}

func TestNewUnique(t *testing.T) {
	const n = 200
	seen := make(map[string]struct{}, n)
	for i := 0; i < n; i++ {
		id := New()
		if _, dup := seen[id]; dup {
			t.Fatalf("duplicate id after %d calls: %s", i, id)
		}
		seen[id] = struct{}{}
	}
}

func TestNewConcurrent(t *testing.T) {
	const workers = 8
	const each = 50
	var mu sync.Mutex
	seen := make(map[string]struct{}, workers*each)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ids := make([]string, each)
			for i := range ids {
				ids[i] = New()
			}
			mu.Lock()
			defer mu.Unlock()
			for _, id := range ids {
				if _, dup := seen[id]; dup {
					t.Errorf("duplicate id: %s", id)
					return
				}
				seen[id] = struct{}{}
			}
		}()
	}
	wg.Wait()
}

func isCrockford(c byte) bool {
	for i := 0; i < len(crockford); i++ {
		if crockford[i] == c {
			return true
		}
	}
	return false
}
