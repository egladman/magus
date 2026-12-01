package session

import "time"

// Serializing the store's one read-modify-write. Appending a record needs no lock;
// building a dedup set from the whole store and appending against it does, and
// LoadEvents is the only caller that does.

// loadLockName is the lock file, beside the invocation files it guards. A dotfile so a
// reader walking the store for records does not have to know about it.
const loadLockName = ".load.lock"

// loadLockTimeout bounds the wait for another loader. It is generous because the holder
// does real work (a first ingest of a machine's transcript history measured 11s) and
// short enough that a stale holder cannot wedge a caller for the day. Giving up is safe:
// this load stores nothing and the next picks up the same events.
const loadLockTimeout = 2 * time.Minute
