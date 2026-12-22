package cache

import (
	"container/list"
	"path/filepath"
	"sync"
	"time"
)

type entry struct {
	key       string
	value     []byte
	expiresAt time.Time
}

// MemoryLRU is a thread-safe bounded L1 cache with TTL expiration and LRU eviction.
// Limits: maxEntries (0 = unlimited) and maxBytes (0 = unlimited). Eviction drops
// least-recently-used entries until both limits hold; total bytes never exceed maxBytes.
type MemoryLRU struct {
	mu         sync.Mutex
	maxEntries int
	maxBytes   int64
	curBytes   int64
	items      map[string]*list.Element
	order      *list.List
}

// NewMemoryLRU constructs a bounded in-memory cache (default maxsize=256 entries).
func NewMemoryLRU(maxsize int) *MemoryLRU {
	if maxsize <= 0 {
		maxsize = 256
	}
	return &MemoryLRU{
		maxEntries: maxsize,
		items:      make(map[string]*list.Element, maxsize),
		order:      list.New(),
	}
}

// NewMemoryLRUWithMaxBytes constructs a byte-bounded in-memory cache (default 32 MB).
func NewMemoryLRUWithMaxBytes(maxBytes int64) *MemoryLRU {
	if maxBytes <= 0 {
		maxBytes = 32 << 20
	}
	return &MemoryLRU{
		maxBytes: maxBytes,
		items:    make(map[string]*list.Element),
		order:    list.New(),
	}
}

// Get returns cached bytes and remaining TTL if present and unexpired.
func (m *MemoryLRU) Get(key string) ([]byte, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	el, ok := m.items[key]
	if !ok {
		return nil, false
	}
	it := el.Value.(*entry)
	if time.Now().After(it.expiresAt) {
		m.removeElement(el)
		return nil, false
	}
	m.order.MoveToBack(el)
	cp := make([]byte, len(it.value))
	copy(cp, it.value)
	return cp, true
}

// Set inserts or updates a key with the given TTL, evicting LRU entries while
// either the byte or entry limit is exceeded. Values larger than maxBytes are dropped.
func (m *MemoryLRU) Set(key string, val []byte, ttl time.Duration) {
	if ttl <= 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	size := int64(len(val))
	if m.maxBytes > 0 && size > m.maxBytes {
		if el, ok := m.items[key]; ok {
			m.removeElement(el)
		}
		return
	}

	cp := make([]byte, len(val))
	copy(cp, val)

	var el *list.Element
	if existing, ok := m.items[key]; ok {
		el = existing
		it := el.Value.(*entry)
		m.curBytes += size - int64(len(it.value))
		it.value = cp
		it.expiresAt = time.Now().Add(ttl)
		m.order.MoveToBack(el)
	} else {
		el = m.order.PushBack(&entry{
			key:       key,
			value:     cp,
			expiresAt: time.Now().Add(ttl),
		})
		m.items[key] = el
		m.curBytes += size
	}

	for m.overLimit() {
		front := m.order.Front()
		if front == nil {
			break
		}
		if front == el {
			// Only this entry remains and still exceeds a byte limit: drop it.
			if m.maxBytes > 0 && m.curBytes > m.maxBytes {
				m.removeElement(front)
			}
			break
		}
		m.removeElement(front)
	}
}

func (m *MemoryLRU) overLimit() bool {
	if m.maxBytes > 0 && m.curBytes > m.maxBytes {
		return true
	}
	return m.maxEntries > 0 && m.order.Len() > m.maxEntries
}

// Delete removes a single key.
func (m *MemoryLRU) Delete(key string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if el, ok := m.items[key]; ok {
		m.removeElement(el)
	}
}

// InvalidatePattern removes keys matching a glob pattern (e.g. "bandar_*").
func (m *MemoryLRU) InvalidatePattern(pattern string) int {
	m.mu.Lock()
	defer m.mu.Unlock()

	removed := 0
	for k, el := range m.items {
		if matchGlob(pattern, k) {
			m.removeElement(el)
			removed++
		}
	}
	return removed
}

// Len returns current item count.
func (m *MemoryLRU) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.items)
}

// Bytes returns current stored payload bytes.
func (m *MemoryLRU) Bytes() int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.curBytes
}

func (m *MemoryLRU) removeElement(el *list.Element) {
	it := el.Value.(*entry)
	delete(m.items, it.key)
	m.order.Remove(el)
	m.curBytes -= int64(len(it.value))
}

func matchGlob(pattern, key string) bool {
	if pattern == "*" || pattern == "" {
		return true
	}
	matched, err := filepath.Match(pattern, key)
	if err != nil {
		return false
	}
	return matched
}
