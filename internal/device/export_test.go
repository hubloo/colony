package device

// OnWait has p tell waiting, when it has room, each time a lease starts waiting for a place.
func OnWait(p *Pool, waiting chan<- struct{}) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.onWait = func() {
		select {
		case waiting <- struct{}{}:
		default:
		}
	}
}
