package cache

import (
	"math"
	"math/rand/v2"
	"slices"
	"sync"
	"testing"
)

// newCache returns a cache for n entries.
func newCache(t testing.TB, n int) *Cache[int, int] {
	t.Helper()
	c, err := New[int, int](float64(n)/1024, 1<<20) // n entries of 1 MB
	if err != nil {
		t.Fatal(err)
	}
	if c.max != n {
		t.Fatalf("room for %d entries, want %d", c.max, n)
	}
	return c
}

// keys returns the keys from most to least recently used, and checks that the
// links agree in both directions and with the index.
func keys(t *testing.T, c *Cache[int, int]) []int {
	t.Helper()
	var got []int
	prev := int32(none)
	for i := c.head; i != none; prev, i = i, c.entries[i].next {
		e := c.entries[i]
		if at, ok := c.index[e.key]; e.prev != prev || !ok || at != i || len(got) > c.max {
			t.Fatalf("broken links at position %d: %+v", i, e)
		}
		got = append(got, e.key)
	}
	if c.tail != prev || len(c.index) != len(got) {
		t.Fatalf("tail %d, want %d; %d keys in index, want %d", c.tail, prev, len(c.index), len(got))
	}
	return got
}

func TestMaxEntries(t *testing.T) {
	for name, tc := range map[string]struct {
		maxGB     float64
		entrySize int64
		want      int // 0 means an error
	}{
		"1 GB of 1 KB":   {1, 1024, 1 << 20},
		"half a GB":      {0.5, 1024, 1 << 19},
		"rounds down":    {1, 1<<29 + 1, 1},
		"exactly one":    {1, 1 << 30, 1},
		"does not fit":   {1, 1<<30 + 1, 0},
		"no space":       {0, 1024, 0},
		"negative space": {-1, 1024, 0},
		"NaN":            {math.NaN(), 1024, 0},
		"infinite":       {math.Inf(1), 1024, 0},
		"no entry size":  {1, 0, 0},
		"below minimum":  {1, 39, 0}, // a string and a slice header take 40
	} {
		c, err := New[string, []byte](tc.maxGB, tc.entrySize)
		if (err != nil) != (tc.want == 0) || (c != nil && c.max != tc.want) {
			t.Errorf("%s: got %v, %v; want %d entries", name, c, err, tc.want)
		}
	}
}

func TestRefusesTooManyEntries(t *testing.T) {
	if _, err := New[uint8, uint8](8, 2); err == nil {
		t.Error("no error for 2^32 entries")
	}
}

func TestDropsLeastRecentlyUsed(t *testing.T) {
	c := newCache(t, 3)
	for k := 1; k <= 3; k++ {
		c.Put(k, k*10)
	}
	c.Get(1)
	c.Put(4, 40) // drops 2
	if got := keys(t, c); !slices.Equal(got, []int{4, 1, 3}) {
		t.Errorf("got %v, want [4 1 3]", got)
	}
	if _, ok := c.Get(2); ok {
		t.Error("2 is still there")
	}
	if v, ok := c.Get(1); !ok || v != 10 {
		t.Errorf("got %d, %v for 1", v, ok)
	}
}

// TestMatchesSimpleModel compares the cache with an obviously correct one: a
// plain list, most recently used first.
func TestMatchesSimpleModel(t *testing.T) {
	type pair struct{ k, v int }
	for _, size := range []int{1, 2, 7, 40} {
		c, rnd := newCache(t, size), rand.New(rand.NewPCG(1, uint64(size)))
		var model []pair
		take := func(k int) (pair, bool) {
			i := slices.IndexFunc(model, func(p pair) bool { return p.k == k })
			if i < 0 {
				return pair{}, false
			}
			p := model[i]
			model = slices.Delete(model, i, i+1)
			return p, true
		}
		for step := range 20000 {
			k := rnd.IntN(size * 2)
			switch op := rnd.IntN(10); {
			case op < 5:
				v, ok := c.Get(k)
				p, want := take(k)
				if want {
					model = slices.Insert(model, 0, p)
				}
				if ok != want || v != p.v {
					t.Fatalf("size %d, step %d: Get(%d) = %d, %v; want %d, %v", size, step, k, v, ok, p.v, want)
				}
			case op < 9:
				c.Put(k, step)
				take(k)
				model = slices.Insert(model, 0, pair{k, step})
				model = model[:min(len(model), size)]
			default:
				if _, want := take(k); c.Delete(k) != want {
					t.Fatalf("size %d, step %d: Delete(%d) != %v", size, step, k, want)
				}
			}
			got := keys(t, c)
			if !slices.EqualFunc(got, model, func(k int, p pair) bool { return k == p.k }) || c.Len() != len(model) {
				t.Fatalf("size %d, step %d: got %v, want %v", size, step, got, model)
			}
		}
	}
}

func TestConcurrentUse(t *testing.T) {
	c := newCache(t, 50)
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for i := range 5000 {
				k := (i*7 + g) % 100
				if v, ok := c.Get(k); ok && v != k {
					t.Errorf("got %d for %d", v, k)
				}
				c.Put(k, k)
				if i%10 == 0 {
					c.Delete(k)
				}
			}
		})
	}
	wg.Wait()
	keys(t, c)
}

func BenchmarkGet(b *testing.B) {
	const n = 1 << 17
	c := newCache(b, n)
	for i := range n {
		c.Put(i, i)
	}
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		c.Get(i * 7919 % n)
	}
}

func BenchmarkPutWhenFull(b *testing.B) {
	const n = 1 << 17
	c := newCache(b, n)
	for i := range n {
		c.Put(i, i)
	}
	b.ReportAllocs()
	for i := n; b.Loop(); i++ {
		c.Put(i, i)
	}
}
