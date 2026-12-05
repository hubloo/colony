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

// OnJoin has the devices d tell joined, when it has room, each time a request joins a lease in
// progress.
func OnJoin(d Devices, joined chan<- struct{}) {
	s := d.(*service)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onJoin = func() {
		select {
		case joined <- struct{}{}:
		default:
		}
	}
}

// Settle waits until the leases in progress on the devices d ended.
func Settle(d Devices) {
	s := d.(*service)
	s.mu.Lock()
	var waits []<-chan struct{}
	for _, pr := range s.preps {
		waits = append(waits, pr.done)
	}
	s.mu.Unlock()
	for _, done := range waits {
		<-done
	}
}
