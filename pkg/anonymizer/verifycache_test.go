package anonymizer

import (
	"context"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bornholm/go-anon/pkg/ner"
)

// countingCache wraps a VerificationCache and counts the hits and the misses,
// the way a caller measuring the cache would.
type countingCache struct {
	VerificationCache
	mu      sync.Mutex
	lookups int
	stores  int
}

func (c *countingCache) Lookup(key VerificationKey) (*VerificationReport, bool) {
	c.mu.Lock()
	c.lookups++
	c.mu.Unlock()
	return c.VerificationCache.Lookup(key)
}

func (c *countingCache) Store(key VerificationKey, report *VerificationReport) {
	c.mu.Lock()
	c.stores++
	c.mu.Unlock()
	c.VerificationCache.Store(key, report)
}

// identifyingCache keeps the last verdict it was given, whatever the key.
type identifyingCache struct {
	mu     sync.Mutex
	report *VerificationReport
}

// It honours the interface contract: Lookup hands out a copy, Store keeps its
// own snapshot.
func (c *identifyingCache) Lookup(VerificationKey) (*VerificationReport, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.report == nil {
		return nil, false
	}
	return c.report.clone(), true
}

func (c *identifyingCache) Store(_ VerificationKey, report *VerificationReport) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.report = report.clone()
}

// testedCacheUses caches nothing: it must never be reached.
type nopCache struct{}

func (nopCache) Lookup(VerificationKey) (*VerificationReport, bool) { return nil, false }
func (nopCache) Store(VerificationKey, *VerificationReport)         {}

var _ VerificationCache = (*countingCache)(nil)
var _ VerificationCache = (*identifyingCache)(nil)
var _ VerificationCache = nopCache{}

func leakyAnonymizer(surface string) *Anonymizer {
	entities := []ner.Entity{
		{Text: surface, Type: ner.TypePER, Start: 0, End: len(surface), Confidence: 1.0},
	}
	return New(&mockRecognizer{entities: entities}, Config{
		Strategy:      TagReplace,
		ConsistentMap: true,
		Passes:        []AnonymizePass{leakyPass(surface)},
	})
}

func fixedEntitiesAnonymizer(entities []ner.Entity) *Anonymizer {
	return New(&mockRecognizer{entities: entities}, Config{Strategy: TagReplace, ConsistentMap: true})
}

// Entries are keyed on everything the verification reads: a change of any
// input gives a different key, so a cached report can never answer for an
// input the full verification would have judged differently.
func TestVerifyCache_KeyDependsOnEveryInput(t *testing.T) {
	base := func() (string, *Result, []ner.RegexPattern) {
		res := &Result{
			Text: "Écrire à [PERSON_1] demain.",
			Entities: []ner.Entity{
				{Text: "Jean Dupont", Type: ner.TypePER, Start: 0, End: 11},
			},
			OriginalToPlaceholder: map[string]string{"Jean Dupont": "[PERSON_1]"},
		}
		return "Écrire à Jean Dupont demain.", res, DefaultVerifyPatterns()
	}
	key := func() VerificationKey {
		original, res, patterns := base()
		return digestVerifyMaterial(original, res, patterns)
	}
	reference := key()
	if key() != reference {
		t.Fatal("the key of the same input is not stable")
	}

	cases := []struct {
		name   string
		mutate func(original *string, res *Result, patterns *[]ner.RegexPattern)
	}{
		{"original text", func(o *string, _ *Result, _ *[]ner.RegexPattern) { *o += " " }},
		{"output text", func(_ *string, r *Result, _ *[]ner.RegexPattern) { r.Text += " " }},
		{"mapping value", func(_ *string, r *Result, _ *[]ner.RegexPattern) {
			r.OriginalToPlaceholder["Jean Dupont"] = "[PERSON_2]"
		}},
		{"mapping surface", func(_ *string, r *Result, _ *[]ner.RegexPattern) {
			r.OriginalToPlaceholder["Jeanne Dupont"] = "[PERSON_1]"
		}},
		{"mapping emptiness", func(_ *string, r *Result, _ *[]ner.RegexPattern) {
			r.OriginalToPlaceholder = map[string]string{}
		}},
		{"entity type", func(_ *string, r *Result, _ *[]ner.RegexPattern) {
			r.Entities[0].Type = ner.TypeORG
		}},
		{"entity text", func(_ *string, r *Result, _ *[]ner.RegexPattern) {
			r.Entities[0].Text = "Jeanne Dupont"
		}},
		{"entity count", func(_ *string, r *Result, _ *[]ner.RegexPattern) {
			r.Entities = append(r.Entities, ner.Entity{Text: "Paris", Type: ner.TypeLOC})
		}},
		{"pattern count", func(_ *string, _ *Result, p *[]ner.RegexPattern) {
			*p = append((*p)[:len(*p)-1], (*p)[len(*p)-1], ner.RegexPattern{})
		}},
		{"pattern expression", func(_ *string, _ *Result, p *[]ner.RegexPattern) {
			(*p)[0].Re = regexp.MustCompile("autre")
		}},
		{"pattern submatch", func(_ *string, _ *Result, p *[]ner.RegexPattern) {
			(*p)[0].Submatch++
		}},
		{"pattern entity type", func(_ *string, _ *Result, p *[]ner.RegexPattern) {
			(*p)[0].EntityType = ner.EntityType("autre")
		}},
		{"pattern order", func(_ *string, _ *Result, p *[]ner.RegexPattern) {
			(*p)[0], (*p)[1] = (*p)[1], (*p)[0]
		}},
		{"pattern nil regex", func(_ *string, _ *Result, p *[]ner.RegexPattern) {
			(*p)[0].Re = nil
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			original, res, patterns := base()
			tc.mutate(&original, res, &patterns)
			if got := digestVerifyMaterial(original, res, patterns); got == reference {
				t.Errorf("changing the %s left the key unchanged", tc.name)
			}
		})
	}
}

// A field carrying its length, two inputs cannot be swapped for one another
// by moving a character across a field boundary.
func TestVerifyCache_FieldsAreNotAmbiguous(t *testing.T) {
	patterns := []ner.RegexPattern{{EntityType: "A"}}
	a := digestVerifyMaterial("ab", &Result{Text: "c"}, patterns)
	b := digestVerifyMaterial("a", &Result{Text: "bc"}, patterns)
	if a == b {
		t.Fatal("moving a character between two fields left the key unchanged")
	}
}

// With the default Config the counters of the shared session move on to the
// next index on every call: the placeholders, and with them the material,
// differ and no entry is reused. ConsistentMap is what makes a replay hit.
func TestVerifyCache_DefaultConfigMissesOnAReplay(t *testing.T) {
	entities := []ner.Entity{
		{Text: "Jean Dupont", Type: ner.TypePER, Start: 0, End: 11, Confidence: 1.0},
	}
	cache := &countingCache{VerificationCache: NewVerificationCache(1<<20, time.Hour)}
	anonymizer := New(&mockRecognizer{entities: entities}, Config{Strategy: TagReplace})
	session := NewSession()

	for range 2 {
		if _, err := anonymizer.Anonymize(context.Background(), "Jean Dupont habite ici.", WithVerification(), WithVerificationCache(cache), WithSession(session)); err != nil {
			t.Fatal(err)
		}
	}
	if cache.lookups != 2 || cache.stores != 2 {
		t.Fatalf("lookups=%d stores=%d, want two misses: without ConsistentMap the indices keep moving", cache.lookups, cache.stores)
	}
}

// A Hash placeholder carries no nonce and a digest that is stable by
// construction: two calls hit without any shared Session, the cache being the
// only thing shared.
func TestVerifyCache_HashStrategyHitsWithoutASharedSession(t *testing.T) {
	entities := []ner.Entity{
		{Text: "Jean Dupont", Type: ner.TypePER, Start: 0, End: 11, Confidence: 1.0},
	}
	cache := &countingCache{VerificationCache: NewVerificationCache(1<<20, time.Hour)}
	anonymizer := New(&mockRecognizer{entities: entities}, Config{Strategy: Hash})
	key := HashKey("0123456789abcdef0123456789abcdef")

	for range 2 {
		if _, err := anonymizer.Anonymize(context.Background(), "Jean Dupont habite ici.", WithHashKey(key), WithVerification(), WithVerificationCache(cache)); err != nil {
			t.Fatal(err)
		}
	}
	if cache.lookups != 2 || cache.stores != 1 {
		t.Fatalf("lookups=%d stores=%d, want one miss then a hit under Hash", cache.lookups, cache.stores)
	}
}

// A cached report is only given back for the very same input, and the report
// returned is a copy: editing it does not corrupt the cache.
func TestVerifyCache_HitReturnsACopyOfTheStoredReport(t *testing.T) {
	cache := &countingCache{VerificationCache: NewVerificationCache(1<<20, time.Hour)}
	anonymizer := leakyAnonymizer("Jean Dupont")

	session := NewSession()
	first, err := anonymizer.Anonymize(context.Background(), "Jean Dupont habite ici.", WithVerification(), WithVerificationCache(cache), WithSession(session))
	if err != nil {
		t.Fatal(err)
	}
	if first.Verification.OK() {
		t.Fatal("the leaky pass must be reported")
	}
	leaks := len(first.Verification.Leaks)
	if cache.lookups != 1 || cache.stores != 1 {
		t.Fatalf("lookups=%d stores=%d, want one miss", cache.lookups, cache.stores)
	}

	second, err := anonymizer.Anonymize(context.Background(), "Jean Dupont habite ici.", WithVerification(), WithVerificationCache(cache), WithSession(session))
	if err != nil {
		t.Fatal(err)
	}
	if cache.lookups != 2 || cache.stores != 1 {
		t.Fatalf("lookups=%d stores=%d, want one hit on the same input", cache.lookups, cache.stores)
	}
	if len(second.Verification.Leaks) != leaks {
		t.Fatalf("a cache hit reported %d leaks, the verification %d", len(second.Verification.Leaks), leaks)
	}
	// Editing the first report (and the second one) must not reach the cache.
	first.Verification.Leaks[0].Start = 99
	second.Verification.Leaks[0].Start = 42
	third, err := anonymizer.Anonymize(context.Background(), "Jean Dupont habite ici.", WithVerification(), WithVerificationCache(cache), WithSession(session))
	if err != nil {
		t.Fatal(err)
	}
	if cache.stores != 1 {
		t.Fatalf("stores=%d, want the third call to hit too", cache.stores)
	}
	if third.Verification.Leaks[0].Start == 99 || third.Verification.Leaks[0].Start == 42 {
		t.Fatalf("editing a report reached the cache: %v", third.Verification.Leaks)
	}

	// A fresh session draws another nonce, so the placeholders differ and the
	// material with them: the report must agree with a full verification.
	fresh, err := anonymizer.Anonymize(context.Background(), "Jean Dupont habite ici.", WithVerification(), WithVerificationCache(cache), WithSession(NewSession()))
	if err != nil {
		t.Fatal(err)
	}
	if cache.stores != 2 {
		t.Fatalf("stores=%d, want a miss for a material with other placeholders", cache.stores)
	}
	if len(fresh.Verification.Leaks) != leaks {
		t.Fatalf("a miss on another nonce reported %d leaks, the verification %d", len(fresh.Verification.Leaks), leaks)
	}
}

// The cache reports exactly what a full verification reports, on the same
// input: hits and misses are indistinguishable to the caller.
func TestVerifyCache_ReportIsTheOneAFullVerificationGives(t *testing.T) {
	anonymizer := leakyAnonymizer("Jean Dupont")
	cache := &countingCache{VerificationCache: NewVerificationCache(1<<20, time.Hour)}
	session := NewSession()
	for i := range 3 {
		res, err := anonymizer.Anonymize(context.Background(), "Jean Dupont habite ici.", WithVerification(), WithVerificationCache(cache), WithSession(session))
		if err != nil {
			t.Fatal(err)
		}
		reference := VerifyWithPatterns("Jean Dupont habite ici.", res, DefaultVerifyPatterns())
		if len(res.Verification.Leaks) != len(reference.Leaks) {
			t.Fatalf("run %d: %d leaks, a full verification %d", i, len(res.Verification.Leaks), len(reference.Leaks))
		}
		for j := range reference.Leaks {
			if res.Verification.Leaks[j] != reference.Leaks[j] {
				t.Fatalf("run %d: leak %d = %v, a full verification %v", i, j, res.Verification.Leaks[j], reference.Leaks[j])
			}
		}
	}
	if cache.lookups != 3 || cache.stores != 1 {
		t.Fatalf("lookups=%d stores=%d, want one miss then two hits", cache.lookups, cache.stores)
	}
}

// The report travels through the cache under a key that holds nothing of the
// text: two different inputs give two different keys even when the cache would
// answer anything.
func TestVerifyCache_AMissOnADifferentInputIsNotAHit(t *testing.T) {
	anonymizer := fixedEntitiesAnonymizer(nil)
	cache := &countingCache{VerificationCache: NewVerificationCache(1<<20, time.Hour)}
	session := NewSession()

	if _, err := anonymizer.Anonymize(context.Background(), "Écrire à alice@example.com.", WithVerification(), WithVerificationCache(cache), WithSession(session)); err != nil {
		t.Fatal(err)
	}
	if _, err := anonymizer.Anonymize(context.Background(), "Écrire à bob@example.com.", WithVerification(), WithVerificationCache(cache), WithSession(session)); err != nil {
		t.Fatal(err)
	}
	if cache.lookups != 2 || cache.stores != 2 {
		t.Fatalf("lookups=%d stores=%d, want 2 misses on two different texts", cache.lookups, cache.stores)
	}

	// The same text twice is one miss and one hit.
	if _, err := anonymizer.Anonymize(context.Background(), "Écrire à bob@example.com.", WithVerification(), WithVerificationCache(cache), WithSession(session)); err != nil {
		t.Fatal(err)
	}
	if cache.lookups != 3 || cache.stores != 2 {
		t.Fatalf("lookups=%d stores=%d, want a hit on the text already verified", cache.lookups, cache.stores)
	}
}

// A cache keyed on a shortened form (a prefix of the material, say) would let
// a report through for another input, and with it a leak as clear as the one
// the cache was told about. The report returned is the one stored, so a
// caller supplying its own cache gets what it asked for; the cache in this
// package never confuses two inputs (the key test above).
func TestVerifyCache_ACallerSuppliedCacheIsTrusted(t *testing.T) {
	leaking := &VerificationReport{Leaks: []Leak{{Kind: LeakKnownEntity, Type: ner.TypePER, Start: 0, End: 4}}}
	cache := &identifyingCache{report: leaking}
	res := &Result{Text: "rien à signaler"}
	report := VerifyWithCache("source", res, nil, cache)
	if len(report.Leaks) != 1 || report.Leaks[0] != leaking.Leaks[0] {
		t.Fatalf("report = %v, want the one the cache returned", report)
	}
}

// Without the option, the verification runs every time and the cache is never
// consulted.
func TestVerifyCache_NotUsedWithoutTheOption(t *testing.T) {
	anonymizer := leakyAnonymizer("Jean Dupont")
	cache := &countingCache{VerificationCache: NewVerificationCache(1<<20, time.Hour)}
	for range 2 {
		if _, err := anonymizer.Anonymize(context.Background(), "Jean Dupont habite ici.", WithVerification()); err != nil {
			t.Fatal(err)
		}
	}
	if cache.lookups != 0 || cache.stores != 0 {
		t.Fatalf("the verification reached the cache without WithVerificationCache: lookups=%d stores=%d", cache.lookups, cache.stores)
	}
}

// In strict mode a leak found in the cache blocks the request, just as a leak
// found by a fresh verification does.
func TestVerifyCache_StrictModeBlocksFromACacheHit(t *testing.T) {
	cache := &countingCache{VerificationCache: NewVerificationCache(1<<20, time.Hour)}
	anonymizer := leakyAnonymizer("Jean Dupont")
	session := NewSession()
	if _, err := anonymizer.Anonymize(context.Background(), "Jean Dupont habite ici.", WithVerification(), WithVerificationCache(cache), WithSession(session)); err != nil {
		t.Fatal(err)
	}
	res, err := anonymizer.Anonymize(context.Background(), "Jean Dupont habite ici.", WithStrictVerification(), WithVerificationCache(cache), WithSession(session))
	if err == nil {
		t.Fatal("a leak found in the cache must still block the request")
	}
	if cache.stores != 1 {
		t.Fatalf("stores=%d, want the strict call to answer from the cached entry", cache.stores)
	}
	if res != nil {
		t.Fatalf("strict verification returned a result: %+v", res)
	}
	if !strings.Contains(err.Error(), "1 fuite") {
		t.Fatalf("error = %v, want the cached leak count", err)
	}
}

// A nil cache verifies every time, as without the option.
func TestVerifyCache_NilCacheVerifiesEveryTime(t *testing.T) {
	anonymizer := leakyAnonymizer("Jean Dupont")
	for range 2 {
		res, err := anonymizer.Anonymize(context.Background(), "Jean Dupont habite ici.", WithVerification(), WithVerificationCache(nil))
		if err != nil {
			t.Fatal(err)
		}
		if res.Verification.OK() {
			t.Fatal("a nil cache must not skip the verification")
		}
	}
}

// The cache keeps nothing beyond its bound and forgets an entry it has not
// been asked for in a while.
func TestNewVerificationCache_EvictsBeyondItsBoundAndAfterTTL(t *testing.T) {
	now := time.Unix(0, 0)
	cache := NewVerificationCache(1, time.Hour)
	concrete := cache.(*verifyCache)
	concrete.now = func() time.Time { return now }

	key := VerificationKey{1}
	report := &VerificationReport{Leaks: []Leak{{Kind: LeakKnownEntity, Start: 0, End: 1}}}
	cache.Store(key, report)
	if _, ok := cache.Lookup(key); ok {
		t.Fatal("a cache with room for less than one entry kept it")
	}

	cache = NewVerificationCache(1<<20, time.Hour)
	concrete = cache.(*verifyCache)
	concrete.now = func() time.Time { return now }
	cache.Store(key, report)
	if _, ok := cache.Lookup(key); !ok {
		t.Fatal("the entry just stored is missing")
	}
	now = now.Add(2 * time.Hour)
	if _, ok := cache.Lookup(key); ok {
		t.Fatal("the entry outlived its ttl")
	}

	// The bound drops the oldest entry first.
	cache = NewVerificationCache(verifyCacheEntryOverhead+100, time.Hour)
	concrete = cache.(*verifyCache)
	concrete.now = func() time.Time { return now }
	for i := range 3 {
		cache.Store(VerificationKey{byte(i)}, report)
	}
	if concrete.bytes > concrete.maxBytes {
		t.Fatalf("the cache holds %d bytes for a bound of %d", concrete.bytes, concrete.maxBytes)
	}
	if _, ok := cache.Lookup(VerificationKey{byte(2)}); !ok {
		t.Fatal("the most recent entry is missing")
	}
}

// A report stored under a key is given back as it was stored, and a second
// store under the same key replaces the first.
func TestVerifyCache_StoreReplacesTheSameKey(t *testing.T) {
	cache := NewVerificationCache(1<<20, time.Hour)
	key := VerificationKey{7}
	cache.Store(key, &VerificationReport{Leaks: []Leak{{Kind: LeakRegexHit, Start: 0, End: 1}}})
	stored := &VerificationReport{Leaks: []Leak{
		{Kind: LeakKnownEntity, Start: 2, End: 3},
		{Kind: LeakRegexHit, Start: 4, End: 5},
	}}
	cache.Store(key, stored)
	// Editing the report handed to Store must not reach the entry.
	stored.Leaks[0].End = 99
	stored.Leaks = stored.Leaks[:1]
	report, ok := cache.Lookup(key)
	if !ok {
		t.Fatal("the entry is missing")
	}
	if len(report.Leaks) != 2 || report.Leaks[0].Kind != LeakKnownEntity || report.Leaks[0].End != 3 {
		t.Fatalf("report = %v, want the second one stored, untouched", report.Leaks)
	}
}

// A report stored under a key is kept whole, not reduced to its leaks: a field
// added later to VerificationReport would reach a hit as well.
func TestVerifyCache_KeepsTheWholeReport(t *testing.T) {
	cache := NewVerificationCache(1<<20, time.Hour)
	key := VerificationKey{9}
	empty := &VerificationReport{}
	cache.Store(key, empty)
	got, ok := cache.Lookup(key)
	if !ok {
		t.Fatal("the entry is missing")
	}
	if got == empty {
		t.Fatal("Lookup returned the stored report itself, not a copy")
	}
	entry := cache.(*verifyCache).entries[key].Value.(*verifyCacheEntry)
	if entry.report == empty || entry.report == got {
		t.Fatal("the cache does not hold a snapshot of its own")
	}
}

// The cache is safe for concurrent use: two requests replaying the same
// history do not race.
func TestVerificationCache_ConcurrentUse(t *testing.T) {
	cache := NewVerificationCache(1<<20, time.Hour)
	anonymizer := leakyAnonymizer("Jean Dupont")
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				if _, err := anonymizer.Anonymize(context.Background(), "Jean Dupont habite ici.", WithVerification(), WithVerificationCache(cache)); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
}
