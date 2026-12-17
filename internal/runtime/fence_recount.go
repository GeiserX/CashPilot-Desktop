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
	// ctx is the run's context; stop cancels it, and no run starts after.
	ctx     context.Context
	cancel  context.CancelFunc
	stopped bool
}

// requestRecount asks for a recount of the earners behind and outside the
// fence after a change to which earners run: a deploy, a removal, a stop, a
// start or a restart, of the service or of a copy, and a restore. The
// dashboard's fence line reads the cached status, so without it the line
// kept the old count until the next FenceRecheck. It returns at once.
func (p *DockerProvider) requestRecount() {
	if p.fence.waitForMode() {
		return
	}
	p.fence.recountNow()
}

// StopFenceRecounts ends the recount running, drops the one waiting and
// starts no other: Shutdown, so no recount outlives the app.
func (p *DockerProvider) StopFenceRecounts() {
	p.fence.recounts.stop()
}

// waitForMode keeps a request made before any check set the mode as the one
// pending recount, and reports it did. The check that sets the mode starts it
// (setOutsideFrom): that check may have listed the earners before the change.
func (f *fence) waitForMode() bool {
	f.stateMu.Lock()
	defer f.stateMu.Unlock()
	if f.status.Mode != "" {
		return false
	}
	f.recountPending = true
	return true
}

// recountNow queues a recount on a client made now, when the change ends, so
// the recount reads the engine the change was made on.
func (f *fence) recountNow() {
	cli, err := dockerClient()
	if err != nil {
		return
	}
	f.recounts.request(f, cli, func() { _ = cli.Close() })
}

// recountOn recounts the earners now, on cli, for a change made on one
// engine's session (Bound): every request of that removal rides the session's
// one connection, and the session closes when the removal ends, so the
// recount cannot wait for the worker. It is numbered like the worker's and
// bounded by recountTimeout.
func (p *DockerProvider) recountOn(ctx context.Context, cli fenceAPI) {
	rctx, cancel := context.WithTimeout(ctx, recountTimeout)
	defer cancel()
	p.fence.refreshOutside(rctx, cli)
}

// request queues a recount on cli, which done releases, and starts the run
// if none runs. After stop it only releases cli.
func (r *recounter) request(f *fence, cli fenceAPI, done func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped {
		done()
		return
	}
	if r.closeFn != nil {
		r.closeFn()
	}
	r.next, r.closeFn = cli, done
	if r.running {
		return
	}
	if r.ctx == nil {
		r.ctx, r.cancel = context.WithCancel(context.Background())
	}
	r.running = true
	r.idle = make(chan struct{})
	go r.run(f, r.ctx)
}

// run recounts until no request waits, or stop.
func (r *recounter) run(f *fence, base context.Context) {
	for {
		r.mu.Lock()
		cli, done := r.next, r.closeFn
		r.next, r.closeFn = nil, nil
		if cli == nil || r.stopped {
			if done != nil {
				done()
			}
			r.running = false
			close(r.idle)
			r.mu.Unlock()
			return
		}
		r.mu.Unlock()
		ctx, cancel := context.WithTimeout(base, recountTimeout)
		f.refreshOutside(ctx, cli)
		cancel()
		if done != nil {
			done()
		}
	}
}

// stop cancels the recount running, releases the one waiting, refuses every
// later request and returns once the run has ended.
func (r *recounter) stop() {
	r.mu.Lock()
	r.stopped = true
	if r.cancel != nil {
		r.cancel()
	}
	r.mu.Unlock()
	r.wait()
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
