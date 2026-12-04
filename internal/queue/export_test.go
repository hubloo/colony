package queue

import "time"

// SetQueued makes q call queued once a run is queued and the lock let go, before it waits.
func SetQueued(q *Queue, queued func(Run)) { q.queued = queued }

// MaxWait is the longest wait of q.
func MaxWait(q *Queue) time.Duration { return q.maxWait }
