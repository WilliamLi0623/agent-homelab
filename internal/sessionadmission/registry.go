package sessionadmission

import (
	"errors"
	"strings"
	"sync"
)

var ErrBusy = errors.New("Session epoch operation is already in progress")
var ErrInvalidKey = errors.New("invalid Session epoch admission key")

type epochKey struct{ sessionID, epochID string }

// Registry provides one shared, nonblocking slot per Session epoch. The
// Controller must inject the same registry into every effectful service.
// A registry alone cannot mint sender-revocation proof. It must not be copied.
type Registry struct {
	mu    sync.Mutex
	slots map[epochKey]*Lease
}

// Lease retains a slot until the final external effect and sender cleanup end.
// Cancellation alone does not authorize Release. Failed cleanup must retain
// the lease, including through detached login completion. Use the returned
// pointer: a copied or zero lease cannot release an admitted operation.
type Lease struct {
	registry *Registry
	key      epochKey
}

func NewRegistry() *Registry { return &Registry{} }

func (r *Registry) TryAcquire(sessionID, epochID string) (*Lease, error) {
	if r == nil || !validAdmissionID(sessionID) || !validAdmissionID(epochID) {
		return nil, ErrInvalidKey
	}
	key := epochKey{sessionID, epochID}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.slots[key] != nil {
		return nil, ErrBusy
	}
	if r.slots == nil {
		r.slots = make(map[epochKey]*Lease)
	}
	lease := &Lease{registry: r, key: key}
	r.slots[key] = lease
	return lease, nil
}

func (l *Lease) Release() {
	if l == nil || l.registry == nil {
		return
	}
	r := l.registry
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.slots[l.key] == l {
		delete(r.slots, l.key)
	}
}

func validAdmissionID(id string) bool {
	return id != "" && strings.TrimSpace(id) == id && !strings.ContainsAny(id, "\x00\r\n")
}
