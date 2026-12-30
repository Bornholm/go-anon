package anonymizer

import (
	"container/list"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"hash"
	"io"
	"sync"
	"time"
)

// VerificationKey is the digest of the material a report depends on, computed
// with a key that never leaves this package.
type VerificationKey [sha256.Size]byte

// verifySecret keys the digests of every cache of this process. A key is
// compared only within the cache that produced it, so one secret per process
// is enough.
var verifySecret = func() []byte {
	secret := make([]byte, sha256.Size)
	// Never fails: crypto/rand crashes the program rather than return an error.
	_, _ = rand.Read(secret)
	return secret
}()

// verifyCache holds a bounded number of reports in memory.
type verifyCache struct {
	maxBytes int
	ttl      time.Duration
	now      func() time.Time

	mu      sync.Mutex
	entries map[VerificationKey]*list.Element
	recent  *list.List
	bytes   int
}

type verifyCacheEntry struct {
	key      VerificationKey
	report   *VerificationReport
	size     int
	lastRead time.Time
}

// NewVerificationCache returns a verification cache for WithVerificationCache:
// it keeps at most maxBytes of reports (roughly 40 bytes per leak plus 240
// bytes of entry overhead, a deliberate overestimate so that the real cost
// stays under maxBytes) for about ttl since each was last read. The estimate
// counts the leaks and the report struct, not the payload of a field added
// later to VerificationReport: such a field must extend leakBytes too.
//
// It returns nil for a cache with no room, which disables the caching.
func NewVerificationCache(maxBytes int, ttl time.Duration) VerificationCache {
	if maxBytes <= 0 || ttl <= 0 {
		return nil
	}
	return &verifyCache{
		maxBytes: maxBytes,
		ttl:      ttl,
		now:      time.Now,
		entries:  map[VerificationKey]*list.Element{},
		recent:   list.New(),
	}
}

// Lookup returns the report stored under key, or nil and false. The report
// returned is the caller's own: editing it does not touch the cache.
func (c *verifyCache) Lookup(key VerificationKey) (*VerificationReport, bool) {
	c.mu.Lock()
	now := c.now()
	c.evict(now)
	elem, ok := c.entries[key]
	if !ok {
		c.mu.Unlock()
		return nil, false
	}
	entry := elem.Value.(*verifyCacheEntry)
	entry.lastRead = now
	c.recent.MoveToFront(elem)
	// Never modified once stored: readable without the lock.
	report := entry.report
	c.mu.Unlock()

	return report.clone(), true
}

// Store keeps the report under key, as it is now: editing it afterwards does
// not change what the cache gives back. The whole report is kept, not its
// leaks alone, so that a field added to VerificationReport reaches a hit too.
func (c *verifyCache) Store(key VerificationKey, report *VerificationReport) {
	var stored *VerificationReport
	if report != nil {
		stored = report.clone()
	} else {
		stored = &VerificationReport{}
	}
	// The count covers the leaks and the report header; a payload a field added
	// later to VerificationReport carries must be counted in leakBytes too.
	size := verifyCacheEntryOverhead + leakBytes(stored.Leaks)
	if size > c.maxBytes {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if elem, ok := c.entries[key]; ok {
		c.remove(elem)
	}
	c.entries[key] = c.recent.PushFront(&verifyCacheEntry{key: key, report: stored, size: size, lastRead: now})
	c.bytes += size
	c.evict(now)
}

// evict drops the entries that expired, then the oldest ones until the cache
// fits its bound. c.mu is held.
func (c *verifyCache) evict(now time.Time) {
	for elem := c.recent.Back(); elem != nil; elem = c.recent.Back() {
		if c.bytes <= c.maxBytes && now.Sub(elem.Value.(*verifyCacheEntry).lastRead) < c.ttl {
			return
		}
		c.remove(elem)
	}
}

// remove drops elem. c.mu is held.
func (c *verifyCache) remove(elem *list.Element) {
	entry := c.recent.Remove(elem).(*verifyCacheEntry)
	delete(c.entries, entry.key)
	c.bytes -= entry.size
}

// verifyCacheEntryOverhead is about what an entry costs besides its leaks:
// the VerificationReport (40 bytes), the verifyCacheEntry (88), the
// list.Element (40), the map bucket (about 72 for a 32-byte key and a
// pointer), so a little over the estimate on purpose: a bound counts real
// memory.
const verifyCacheEntryOverhead = 240

// leakBytes is about what a copy of leaks costs: a Leak is 40 bytes, plus the
// type string it points at, shared once per report.
func leakBytes(leaks []Leak) int {
	typeBytes := map[string]int{}
	for _, l := range leaks {
		typeBytes[string(l.Type)] = len(string(l.Type))
	}
	size := len(leaks) * 40
	for _, n := range typeBytes {
		size += n
	}
	return size
}

// digest returns the key of a verification material, the fields of which are
// everything the verification reads besides the patterns. Each field carries
// its length, so that two different materials never render the same bytes.
func digestVerifyMaterialFields(fields []string) VerificationKey {
	mac := hmac.New(sha256.New, verifySecret)
	for _, field := range fields {
		writeMaterialField(mac, field)
	}
	var key VerificationKey
	copy(key[:], mac.Sum(nil))
	return key
}

func writeMaterialField(h hash.Hash, field string) {
	var length [8]byte
	binary.BigEndian.PutUint64(length[:], uint64(len(field)))
	h.Write(length[:])
	_, _ = io.WriteString(h, field)
}
