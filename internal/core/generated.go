package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
)

var bg = context.Background()

// generated tracks the config files xNas owns. If somebody edits one by hand,
// xNas reports the difference and leaves the file alone until told otherwise.
type generated struct {
	mu    sync.Mutex
	path  string
	hash  map[string]string
	Drift map[string]bool
}

var errDrift = errors.New("was changed outside xNas")

func loadGenerated(p string) *generated {
	g := &generated{path: p, hash: map[string]string{}, Drift: map[string]bool{}}
	if b, err := os.ReadFile(p); err == nil {
		json.Unmarshal(b, &g.hash)
	}
	return g
}

func (g *generated) write(p, content string, mode os.FileMode) (changed bool, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	cur, rerr := os.ReadFile(p)
	if rerr == nil {
		if string(cur) == content {
			delete(g.Drift, p)
			g.record(p, content)
			return false, nil
		}
		if h, known := g.hash[p]; known && h != hashHex(string(cur)) {
			g.Drift[p] = true
			return false, fmt.Errorf("%s %w", p, errDrift)
		}
	}
	delete(g.Drift, p)
	if err := writeAtomic(p, []byte(content), mode); err != nil {
		return false, err
	}
	g.record(p, content)
	return true, nil
}

func (g *generated) record(p, content string) {
	if h := hashHex(content); g.hash[p] != h {
		g.hash[p] = h
		g.save()
	}
}

func (g *generated) save() {
	b, _ := json.Marshal(g.hash)
	writeAtomic(g.path, b, 0o600)
}

func (g *generated) remove(p string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	os.Remove(p)
	delete(g.hash, p)
	delete(g.Drift, p)
	g.save()
}

// reset forgets manual edits, so the next reconcile writes the managed version.
// The edited file is kept next to the original with a .edited suffix.
func (g *generated) reset() {
	g.mu.Lock()
	defer g.mu.Unlock()
	for p := range g.Drift {
		if b, err := os.ReadFile(p); err == nil {
			writeAtomic(p+".edited", b, 0o600)
		}
		delete(g.hash, p)
	}
	clear(g.Drift)
	g.save()
}

func (g *generated) drifted() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := []string{}
	for p := range g.Drift {
		out = append(out, p)
	}
	return out
}
