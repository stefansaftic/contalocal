package instances

import (
	"context"
	"strconv"
	"sync"
	"time"

	"github.com/stefansaftic/contalocal/internal/store"
)

// step is one stage of an async transition: after the latency, run the driver
// call (if any), then move the instance to status.
type step struct {
	status string
	run    func(ctx context.Context) error
}

// machine serialises all read-modify-write cycles on instances and runs async
// transitions. A newer transition for the same instance supersedes an older one.
type machine struct {
	st      store.Store
	latency time.Duration
	mu      sync.Mutex
	gen     map[int64]int
	wg      sync.WaitGroup
}

func newMachine(st store.Store, latency time.Duration) *machine {
	return &machine{st: st, latency: latency, gen: map[int64]int{}}
}

func key(id int64) string { return strconv.FormatInt(id, 10) }

// mutate runs fn under the lock with the current doc. If fn returns true the
// doc is persisted. With bump set the generation also increments, superseding
// pending async steps (use it for lifecycle changes, not cosmetic ones).
// It returns the generation after the call.
func (m *machine) mutate(id int64, bump bool, fn func(d store.Doc) (bool, error)) (store.Doc, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok, err := m.st.Get(Coll, key(id))
	if err != nil {
		return nil, 0, err
	}
	if !ok {
		return nil, 0, errNotFound
	}
	save, err := fn(d)
	if err != nil {
		return nil, 0, err
	}
	if save {
		if bump {
			m.gen[id]++
		}
		if err := m.st.Put(Coll, key(id), d); err != nil {
			return nil, 0, err
		}
	}
	return d, m.gen[id], nil
}

// begin registers a new instance document and returns its generation.
func (m *machine) begin(id int64, d store.Doc) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gen[id]++
	return m.gen[id], m.st.Put(Coll, key(id), d)
}

// run executes steps for generation g. With zero latency it is synchronous.
func (m *machine) run(id int64, g int, steps []step) {
	if m.latency == 0 {
		m.exec(id, g, steps)
		return
	}
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		m.exec(id, g, steps)
	}()
}

func (m *machine) exec(id int64, g int, steps []step) {
	for _, s := range steps {
		if m.latency > 0 {
			time.Sleep(m.latency)
		}
		if !m.current(id, g) {
			return
		}
		var runErr error
		if s.run != nil {
			runErr = s.run(context.Background())
		}
		m.mu.Lock()
		if m.gen[id] != g { // superseded while the driver was working
			m.mu.Unlock()
			return
		}
		d, ok, err := m.st.Get(Coll, key(id))
		if err == nil && ok {
			if runErr != nil {
				d["status"], d["errorMessage"] = "error", runErr.Error()
			} else {
				d["status"] = s.status
				delete(d, "errorMessage")
			}
			_ = m.st.Put(Coll, key(id), d)
		}
		m.mu.Unlock()
		if runErr != nil {
			return
		}
	}
}

func (m *machine) current(id int64, g int) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.gen[id] == g
}

// remove deletes the instance and invalidates pending steps.
func (m *machine) remove(id int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gen[id]++
	_, _ = m.st.Delete(Coll, key(id))
}

// wait blocks until all async transitions have finished (used by tests).
func (m *machine) wait() { m.wg.Wait() }
