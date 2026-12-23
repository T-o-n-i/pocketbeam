// Opening the on-screen keyboard at a moment when that works.

package main

import "sync"

type keyboardRequest struct {
	title  string
	maxLen int
}

// keyboardQueue holds the one keyboard the app is about to open.
//
// The app must not open a keyboard from inside the handler that delivers
// the previous one's text. InkView is still closing that one, so the new one
// may never show up. Worse, the Go binding drops its reference to the text
// buffer when the handler returns; by then that is the new keyboard's
// buffer, and the garbage collector is free to reuse the memory the user is
// typing into. So a request waits here for keyboardDelay and is then picked
// up by a draw pass, on the event loop.
type keyboardQueue struct {
	mu      sync.Mutex
	pending *keyboardRequest
	due     bool
}

// ask queues r and reports whether the caller has to schedule a release.
// While a request is waiting, further ones are ignored: they come from an
// impatient second tap.
func (q *keyboardQueue) ask(r keyboardRequest) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.pending != nil {
		return false
	}
	q.pending, q.due = &r, false
	return true
}

// release marks the waiting request as due.
func (q *keyboardQueue) release() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.due = q.pending != nil
}

// cancel drops a waiting request, for a user who leaves the screen.
func (q *keyboardQueue) cancel() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.pending, q.due = nil, false
}

// take hands out the request once it is due.
func (q *keyboardQueue) take() (keyboardRequest, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.pending == nil || !q.due {
		return keyboardRequest{}, false
	}
	r := *q.pending
	q.pending, q.due = nil, false
	return r, true
}
