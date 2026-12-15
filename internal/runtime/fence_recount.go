package runtime

import (
	"context"
	"sync"
	"time"
)

// recountTimeout bounds one recount of the earners: a single filtered list.
var recountTimeout = 30 * time.Second

// recounter runs the recounts of the earners that a change asks for, one at a
// time and outside every service's lock. A request while one runs waits as
// the one next recount, so a bulk change lists the earners once or twice, not
// once per service. Each recount is numbered when it starts listing, so a
// slower list never replaces a newer one (setOutsideFrom).
type recounter struct {
	mu sync.Mutex
	// next is the client of the newest request not yet started, nil when none
	// waits. A newer request closes and replaces it.
	next    fenceAPI
	closeFn func()
	running bool
	idle    chan struct{} // closed when the run ends; nil while none runs
}

// requestRecount asks for a recount of the earners behind and outside the
// fence after a change to which earners run: a deploy, a removal, a stop, a
// start or a restart, of the service or of a copy, and a restore. The
// dashboard's fence line reads the cached status, so without it the line
// kept the old count until the next FenceRecheck. It returns at once.
//
// The client is made here, when the change ends, so the recount reads the
// engine the change was made on.
func (p *DockerProvider) requestRecount() {
	if p.fence.cachedMode() == "" {
		// No check has run yet: there is nothing to recount, and the first check
		// counts them all.
		return
	}
	cli, err := dockerClient()
	if err != nil {
		return
	}
	p.fence.recounts.request(&p.fence, cli, func() { _ = cli.Close() })
}

// recountOn recounts the earners now, on cli, for a change made on one
// engine's session (Bound): every request of that removal rides the session's
// one connection, and the session closes when the removal ends, so the
// recount cannot wait for the worker. It is numbered like the worker's and
// bounded by recountTimeout.
func (p *DockerProvider) recountOn(cli fenceAPI) {
	ctx, cancel := context.WithTimeout(context.Background(), recountTimeout)
	defer cancel()
	p.fence.refreshOutside(ctx, cli)
}

// request queues a recount on cli, which done releases, and starts the run
// if none runs.
func (r *recounter) request(f *fence, cli fenceAPI, done func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closeFn != nil {
		r.closeFn()
	}
	r.next, r.closeFn = cli, done
	if r.running {
		return
	}
	r.running = true
	r.idle = make(chan struct{})
	go r.run(f)
}

// run recounts until no request waits.
func (r *recounter) run(f *fence) {
	for {
		r.mu.Lock()
		cli, done := r.next, r.closeFn
		r.next, r.closeFn = nil, nil
		if cli == nil {
			r.running = false
			close(r.idle)
			r.mu.Unlock()
			return
		}
		r.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), recountTimeout)
		f.refreshOutside(ctx, cli)
		cancel()
		if done != nil {
			done()
		}
	}
}

// wait returns once no recount runs or waits.
func (r *recounter) wait() {
	for {
		r.mu.Lock()
		idle, running := r.idle, r.running
		r.mu.Unlock()
		if !running {
			return
		}
		<-idle
	}
}
