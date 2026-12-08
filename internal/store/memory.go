package store

import (
	"encoding/json"
	"sync"
)

type memColl struct {
	order []string
	docs  map[string][]byte
	next  int64
}

// Memory is an in-memory Store. Data is lost on exit.
type Memory struct {
	mu    sync.Mutex
	colls map[string]*memColl
}

func NewMemory() *Memory { return &Memory{colls: map[string]*memColl{}} }

func (m *Memory) coll(name string) *memColl {
	c, ok := m.colls[name]
	if !ok {
		c = &memColl{docs: map[string][]byte{}}
		m.colls[name] = c
	}
	return c
}

func (m *Memory) NextID(coll string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.coll(coll)
	c.next++
	return c.next, nil
}

func (m *Memory) Put(coll, id string, doc Doc) error {
	b, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.coll(coll)
	if _, exists := c.docs[id]; !exists {
		c.order = append(c.order, id)
	}
	c.docs[id] = b
	return nil
}

func (m *Memory) Get(coll, id string) (Doc, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.coll(coll).docs[id]
	if !ok {
		return nil, false, nil
	}
	var d Doc
	return d, true, json.Unmarshal(b, &d)
}

func (m *Memory) Delete(coll, id string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.coll(coll)
	if _, ok := c.docs[id]; !ok {
		return false, nil
	}
	delete(c.docs, id)
	for i, v := range c.order {
		if v == id {
			c.order = append(c.order[:i], c.order[i+1:]...)
			break
		}
	}
	return true, nil
}

func (m *Memory) List(coll string) ([]Doc, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.coll(coll)
	out := make([]Doc, 0, len(c.order))
	for _, id := range c.order {
		var d Doc
		if err := json.Unmarshal(c.docs[id], &d); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, nil
}

func (m *Memory) Reset() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.colls = map[string]*memColl{}
	return nil
}

func (m *Memory) Close() error { return nil }
