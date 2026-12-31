package core

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

type Job struct {
	ID       string    `json:"id"`
	Kind     string    `json:"kind"`
	Title    string    `json:"title"`
	State    string    `json:"state"` // running, done, failed, cancelled
	Started  time.Time `json:"started"`
	Ended    time.Time `json:"ended"`
	Progress int       `json:"progress"` // percent, -1 when unknown
	Error    string    `json:"error,omitempty"`
	Log      []string  `json:"log,omitempty"`
	CanStop  bool      `json:"canStop"`

	js     *jobs
	locks  []string
	cancel context.CancelFunc
	part   string
}

type jobs struct {
	mu   sync.Mutex
	list []*Job // newest first
	path string
	wg   sync.WaitGroup
}

const maxJobs, maxLines = 100, 400

func newJobs(path string) *jobs {
	js := &jobs{path: path}
	if b, err := os.ReadFile(path); err == nil {
		json.Unmarshal(b, &js.list)
	}
	for _, j := range js.list {
		j.js = js
		if j.State == "running" {
			j.State, j.Error, j.Ended = "failed", "interrupted by a restart", time.Now()
		}
	}
	return js
}

// start runs fn in the background. Jobs that share a lock key never overlap.
func (js *jobs) start(kind, title string, canStop bool, locks []string, fn func(context.Context, *Job) error) (*Job, error) {
	js.mu.Lock()
	defer js.mu.Unlock()
	for _, o := range js.list {
		if o.State != "running" {
			continue
		}
		for _, l := range locks {
			if slices.Contains(o.locks, l) {
				return nil, conflict("“%s” is still running", o.Title)
			}
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	j := &Job{ID: randHex(6), Kind: kind, Title: title, State: "running", Started: time.Now(), Progress: -1, CanStop: canStop, js: js, locks: locks, cancel: cancel}
	js.list = append([]*Job{j}, js.list...)
	for i := len(js.list) - 1; i >= maxJobs; i-- {
		if js.list[i].State != "running" {
			js.list = slices.Delete(js.list, i, i+1)
		}
	}
	js.save()
	js.wg.Add(1)
	go func() {
		defer js.wg.Done()
		defer cancel()
		err := func() (err error) {
			defer func() {
				if p := recover(); p != nil {
					log.Printf("panic in job %s: %v", title, p)
					err = fmt.Errorf("internal error")
				}
			}()
			return fn(ctx, j)
		}()
		js.mu.Lock()
		defer js.mu.Unlock()
		j.Ended = time.Now()
		if j.part != "" {
			j.push(j.part)
			j.part = ""
		}
		switch {
		case err == nil:
			j.State, j.Progress = "done", 100
		case ctx.Err() != nil:
			j.State, j.Error = "cancelled", "cancelled"
		default:
			j.State, j.Error = "failed", err.Error()
		}
		js.save()
	}()
	return j.view(false), nil
}

func (js *jobs) save() {
	b, _ := json.Marshal(js.list)
	if err := writeAtomic(js.path, b, 0o600); err != nil {
		log.Printf("jobs: %v", err)
	}
}

func (j *Job) push(line string) {
	line = strings.ToValidUTF8(strings.TrimRight(line, "\r\n "), "")
	if line == "" {
		return
	}
	if len(line) > 500 {
		line = line[:500]
	}
	j.Log = append(j.Log, line)
	if len(j.Log) > maxLines {
		j.Log = slices.Clone(j.Log[len(j.Log)-maxLines:])
	}
}

func (j *Job) logf(f string, a ...any) {
	j.js.mu.Lock()
	defer j.js.mu.Unlock()
	j.push(fmt.Sprintf(f, a...))
}

func (j *Job) setProgress(p int) {
	j.js.mu.Lock()
	j.Progress = min(max(p, -1), 100)
	j.js.mu.Unlock()
}

// Write lets a Job capture program output line by line.
func (j *Job) Write(p []byte) (int, error) {
	j.js.mu.Lock()
	defer j.js.mu.Unlock()
	s := j.part + string(p)
	for {
		i := strings.IndexAny(s, "\r\n")
		if i < 0 {
			break
		}
		line := s[:i]
		if pct, ok := percent(line); ok {
			j.Progress = pct
			if s[i] == '\r' {
				line = "" // progress redraws are not worth keeping
			}
		}
		j.push(line)
		s = s[i+1:]
	}
	if len(s) > 2000 {
		s = ""
	}
	j.part = s
	return len(p), nil
}

func percent(s string) (int, bool) {
	i := strings.IndexByte(s, '%')
	if i < 1 {
		return 0, false
	}
	k := i
	for k > 0 && s[k-1] >= '0' && s[k-1] <= '9' {
		k--
	}
	if k == i || i-k > 3 {
		return 0, false
	}
	n := 0
	fmt.Sscan(s[k:i], &n)
	return n, n <= 100
}

func (j *Job) view(full bool) *Job {
	v := *j
	v.cancel, v.js, v.locks = nil, nil, nil
	if full {
		v.Log = slices.Clone(j.Log)
	} else {
		v.Log = nil
	}
	return &v
}

func (js *jobs) all() []*Job {
	js.mu.Lock()
	defer js.mu.Unlock()
	out := make([]*Job, len(js.list))
	for i, j := range js.list {
		out[i] = j.view(false)
	}
	return out
}

func (js *jobs) get(id string) *Job {
	js.mu.Lock()
	defer js.mu.Unlock()
	for _, j := range js.list {
		if j.ID == id {
			return j.view(true)
		}
	}
	return nil
}

func (js *jobs) stop(id string) error {
	js.mu.Lock()
	defer js.mu.Unlock()
	for _, j := range js.list {
		if j.ID == id && j.State == "running" {
			if !j.CanStop {
				return conflict("this job cannot be stopped safely")
			}
			j.cancel()
			return nil
		}
	}
	return errNotFound
}

func (js *jobs) busy(lock string) bool {
	js.mu.Lock()
	defer js.mu.Unlock()
	for _, j := range js.list {
		if j.State == "running" && slices.Contains(j.locks, lock) {
			return true
		}
	}
	return false
}

func (js *jobs) cancelAll() {
	js.mu.Lock()
	defer js.mu.Unlock()
	for _, j := range js.list {
		if j.State == "running" && j.CanStop {
			j.cancel()
		}
	}
}

func (js *jobs) wait(d time.Duration) {
	done := make(chan struct{})
	go func() { js.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(d):
	}
}
