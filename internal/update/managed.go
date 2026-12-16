package update

import (
	"context"
	"time"
)

type probeMode int

const (
	probePoll    probeMode = iota // GET returns immediately on Windows
	probeCheck                    // wait for the panel probe if necessary
	probeUpgrade                  // always check the current daemon again
)

// A probe is published before it starts. Its result is immutable after done
// closes. Replacing the pointer prevents a late poll from undoing a fresh check.
type managedProbe struct {
	done    chan struct{}
	err     error
	expires time.Time
}

func (m *Manager) managedStatus(ctx context.Context, mode probeMode) (pending bool, err error) {
	if m.osName != "windows" {
		ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		return false, m.managed(ctx)
	}

	m.mu.Lock()
	p := m.probe
	if mode == probeUpgrade || p == nil || (!p.expires.IsZero() && time.Now().After(p.expires)) {
		p = &managedProbe{done: make(chan struct{})}
		m.probe = p
		m.mu.Unlock()
		if mode == probePoll {
			go m.runManagedProbe(context.Background(), p)
			return true, nil
		}
		m.runManagedProbe(ctx, p)
		return false, p.err
	}
	m.mu.Unlock()
	if mode == probePoll {
		select {
		case <-p.done:
			return false, p.err
		default:
			return true, nil
		}
	}
	select {
	case <-p.done:
		return false, p.err
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

func (m *Manager) runManagedProbe(parent context.Context, p *managedProbe) {
	ctx, cancel := context.WithTimeout(parent, commandTimeout)
	defer cancel()
	err := m.managed(ctx)
	ttl := time.Minute
	if err != nil {
		ttl = 15 * time.Second
	}
	if parent.Err() != nil {
		// A disconnected HTTP caller says nothing about the installed task.
		ttl = 0
	}
	m.mu.Lock()
	p.err = err
	p.expires = time.Now().Add(ttl)
	close(p.done)
	m.mu.Unlock()
}
