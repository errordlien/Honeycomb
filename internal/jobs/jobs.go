// Package jobs runs long operations (installs, applies) in the background
// so the UI can poll their progress.
package jobs

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/errordlien/honeycomb/internal/settings"
)

type State string

const (
	Running   State = "running"
	Succeeded State = "succeeded"
	Failed    State = "failed"
)

type Job struct {
	ID       string    `json:"id"`
	Title    string    `json:"title"`
	State    State     `json:"state"`
	Lines    []string  `json:"lines"`
	Error    string    `json:"error,omitempty"`
	Started  time.Time `json:"started"`
	Finished time.Time `json:"finished,omitzero"`
}

// Runner keeps recent jobs in memory. Only one job runs at a time, because
// every job changes the same containers.
type Runner struct {
	mu     sync.Mutex
	jobs   map[string]*Job
	order  []string
	active string

	// Done, if set, hears about every job that ended.
	Done func(Job)
}

func NewRunner() *Runner { return &Runner{jobs: map[string]*Job{}} }

// ErrBusy is returned when another job is still running.
type ErrBusy struct{ Title string }

func (e ErrBusy) Error() string {
	return fmt.Sprintf("%q is still running; wait for it to finish", e.Title)
}

// Start runs fn in the background. fn reports progress with log.
func (r *Runner) Start(title string, fn func(ctx context.Context, log func(string, ...any)) error) (*Job, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.active != "" {
		if j := r.jobs[r.active]; j != nil && j.State == Running {
			return nil, ErrBusy{j.Title}
		}
	}
	j := &Job{ID: settings.RandomString(12), Title: title, State: Running, Started: time.Now()}
	r.jobs[j.ID] = j
	r.order = append(r.order, j.ID)
	if len(r.order) > 50 {
		delete(r.jobs, r.order[0])
		r.order = r.order[1:]
	}
	r.active = j.ID
	logf := func(format string, args ...any) {
		r.mu.Lock()
		j.Lines = append(j.Lines, fmt.Sprintf(format, args...))
		r.mu.Unlock()
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		err := fn(ctx, logf)
		r.mu.Lock()
		j.Finished = time.Now()
		if err != nil {
			j.State = Failed
			j.Error = err.Error()
		} else {
			j.State = Succeeded
		}
		ended := j.copy()
		r.mu.Unlock()
		if r.Done != nil {
			r.Done(*ended)
		}
	}()
	return j.copy(), nil
}

// Get returns a snapshot of a job.
func (r *Runner) Get(id string) (*Job, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	j, ok := r.jobs[id]
	if !ok {
		return nil, false
	}
	return j.copy(), true
}

// Active returns the running job, if any.
func (r *Runner) Active() (*Job, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	j, ok := r.jobs[r.active]
	if !ok || j.State != Running {
		return nil, false
	}
	return j.copy(), true
}

func (j *Job) copy() *Job {
	c := *j
	c.Lines = append([]string(nil), j.Lines...)
	return &c
}
