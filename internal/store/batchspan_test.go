package store

import "testing"

// batchSpan bounds the history scan of Filter.Batch by the time its key carries.
func TestBatchSpan(t *testing.T) {
	const all = int64(1) << 62
	for _, c := range []struct {
		key    string
		lo, hi int64
	}{
		{"ai@498761", 498761 * 3600, 498762 * 3600},
		{"mt-1795542937-12ff66", 1795542937, all},
		{"sweep-1795542457-123456", 1795542457, all}, // an all-digit hex part
		{"import-1795538466", 1795538466, all},
		{"crowdin-pull-1795538466", 1795538466, all},
		{"bulk-x", 0, all},
		{"edit@x", 0, all},
		{"weird", 0, all},
	} {
		if lo, hi := batchSpan(c.key); lo != c.lo || hi != c.hi {
			t.Errorf("%s: [%d, %d), want [%d, %d)", c.key, lo, hi, c.lo, c.hi)
		}
	}
}
