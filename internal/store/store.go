// Package store provides a tiny document store used by all services.
//
// Documents are JSON objects grouped in named collections. List returns
// documents in insertion order, which keeps API output deterministic.
package store

// Doc is a stored JSON document.
type Doc = map[string]any

// Store is implemented by the memory and sqlite backends.
type Store interface {
	// NextID returns the next integer id for a collection, starting at 1.
	NextID(coll string) (int64, error)
	Put(coll, id string, doc Doc) error
	Get(coll, id string) (Doc, bool, error)
	Delete(coll, id string) (bool, error)
	List(coll string) ([]Doc, error)
	// Reset removes all data and counters.
	Reset() error
	Close() error
}
