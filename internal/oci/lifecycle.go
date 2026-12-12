package oci

// Pending is a change in progress on one resource, such as a launch that
// leaves an instance PROVISIONING until it finishes. The zero value holds
// none. The server's lock guards it.
type Pending struct {
	left  int
	apply func()
}

// Begin starts a change that apply finishes, once after reads have seen it
// in progress: at once for 0, and only on Finish for a negative count. A
// change already in progress finishes first.
func (p *Pending) Begin(after int, apply func()) {
	p.Finish()
	if after == 0 {
		apply()
		return
	}
	p.left, p.apply = after, apply
}

// Observe counts a read of the resource, finishing its change once enough
// reads have seen it in progress. A read observes before it answers.
func (p *Pending) Observe() {
	if p.apply == nil || p.left < 0 {
		return
	}
	if p.left > 0 {
		p.left--
		return
	}
	p.Finish()
}

// Finish finishes the change in progress, if any.
func (p *Pending) Finish() {
	if apply := p.apply; apply != nil {
		p.apply = nil
		apply()
	}
}

// Active reports whether a change is in progress.
func (p *Pending) Active() bool { return p.apply != nil }
