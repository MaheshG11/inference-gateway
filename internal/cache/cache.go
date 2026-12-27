// Package cache provides an in-memory cache with a fixed number of entries.
package cache

import (
	"errors"
	"fmt"
	"math"
	"sync"
	"unsafe"
)

const (
	gb   = 1 << 30
	none = -1 // a position that means "no entry"
)

// Cache is a least-recently-used cache: when it is full, adding an entry drops
// the one that was used longest ago. It is safe for concurrent use.
//
// Values are returned as stored, not copied. If V is a slice, map or pointer,
// callers must not modify the data behind it.
type Cache[K comparable, V any] struct {
	max int // entries

	mu      sync.Mutex // needed by Get too, because it changes the order
	index   map[K]int32
	entries []entry[K, V] // entries never move; prev and next hold the order
	head    int32         // most recently used
	tail    int32         // least recently used
	free    int32         // first deleted position; next leads to the others
}

type entry[K comparable, V any] struct {
	key   K
	value V
	prev  int32 // used just after this one
	next  int32 // used just before this one
}

// New returns a cache for maxGB / entrySize entries, where 1 GB is 2^30 bytes.
// entrySize is the size in bytes of one key and value, including the data
// behind strings, slices and pointers. The cache cannot check it, and its own
// bookkeeping comes on top. Room for all entries is allocated here, so that Put
// never has to stop and grow the cache; only the data behind strings, slices
// and pointers is allocated by the caller, later.
func New[K comparable, V any](maxGB float64, entrySize int64) (*Cache[K, V], error) {
	if !(maxGB > 0) { // also catches NaN
		return nil, errors.New("cache: maxGB must be positive")
	}
	var e entry[K, V]
	if least := int64(unsafe.Sizeof(e.key) + unsafe.Sizeof(e.value)); entrySize < max(least, 1) {
		return nil, fmt.Errorf("cache: entrySize is %d bytes, but a key and value take at least %d", entrySize, least)
	}
	n := maxGB * gb / float64(entrySize)
	if n < 1 {
		return nil, fmt.Errorf("cache: an entry of %d bytes does not fit in %g GB", entrySize, maxGB)
	}
	if n > math.MaxInt32 {
		return nil, fmt.Errorf("cache: %.0f entries are too many, the limit is %d", n, math.MaxInt32)
	}
	return &Cache[K, V]{
		max:     int(n),
		index:   make(map[K]int32, int(n)),
		entries: make([]entry[K, V], 0, int(n)),
		head:    none, tail: none, free: none,
	}, nil
}

// Get returns the value for key and marks it as just used.
func (c *Cache[K, V]) Get(key K) (value V, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	i, ok := c.index[key]
	if !ok {
		return value, false
	}
	c.touch(i)
	return c.entries[i].value, true
}

// Put adds or replaces the value for key and marks it as just used.
func (c *Cache[K, V]) Put(key K, value V) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if i, ok := c.index[key]; ok {
		c.entries[i].value = value
		c.touch(i)
		return
	}
	i := c.takeSlot()
	c.entries[i].key, c.entries[i].value = key, value
	c.index[key] = i
	c.pushFront(i)
}

// Delete removes key and reports whether it was there.
func (c *Cache[K, V]) Delete(key K) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	i, ok := c.index[key]
	if !ok {
		return false
	}
	c.unlink(i)
	delete(c.index, key)
	c.entries[i] = entry[K, V]{next: c.free} // drops the value, so it can be freed
	c.free = i
	return true
}

// Len returns the number of entries.
func (c *Cache[K, V]) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.index)
}

// The methods below need c.mu to be held.

// takeSlot returns a position for a new entry: a deleted one, a new one, or
// that of the least recently used entry, which is dropped.
func (c *Cache[K, V]) takeSlot() int32 {
	if i := c.free; i != none {
		c.free = c.entries[i].next
		return i
	}
	n := len(c.entries)
	if n == c.max {
		i := c.tail
		c.unlink(i)
		delete(c.index, c.entries[i].key)
		return i
	}
	c.entries = c.entries[:n+1]
	return int32(n)
}

func (c *Cache[K, V]) touch(i int32) {
	if i != c.head {
		c.unlink(i)
		c.pushFront(i)
	}
}

func (c *Cache[K, V]) pushFront(i int32) {
	c.entries[i].prev, c.entries[i].next = none, c.head
	if c.head != none {
		c.entries[c.head].prev = i
	} else {
		c.tail = i
	}
	c.head = i
}

func (c *Cache[K, V]) unlink(i int32) {
	prev, next := c.entries[i].prev, c.entries[i].next
	if prev != none {
		c.entries[prev].next = next
	} else {
		c.head = next
	}
	if next != none {
		c.entries[next].prev = prev
	} else {
		c.tail = prev
	}
}
