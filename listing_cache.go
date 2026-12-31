package sessionio

// ListingCache is an advisory per-source cache of session listing records. It
// never changes what an adapter lists: a miss, a changed stamp, or an
// unusable cache only costs the source read that produced the record before.
//
// The adapter builds the stamp from file sizes, modification times, and
// identities. It checks any additional files named by the references before
// reusing a record. The cache treats both stamp and references as opaque.
type ListingCache interface {
	// Lookup returns the record and its references if key and stamp match.
	Lookup(key string, stamp string) (SessionRef, []string, bool)
	// Retain stores the record and its references under key and stamp.
	Retain(key string, stamp string, ref SessionRef, references []string)
}

// ListingCacheSource hands an adapter the advisory cache of one source. An
// adapter resolves its own source identity, so the cache file of one source
// never serves another.
type ListingCacheSource interface {
	ListingCache(sourceID string) (ListingCache, bool)
}
