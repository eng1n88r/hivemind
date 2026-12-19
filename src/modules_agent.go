package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"log"
	"sort"
	"time"
)

const (
	moduleWatchFor        = 45 * time.Second
	moduleSnapshotTimeout = 10 * time.Second
	moduleActionTimeout   = 60 * time.Second
	moduleMessageMax      = 8 << 10
	recentActionIDs       = 256
)

var (
	moduleIdleInterval    = 15 * time.Second
	moduleWatchedInterval = 3 * time.Second
	moduleResultBackoff   = 2 * time.Second
)

var errInvalidSnapshot = errors.New("snapshot is not valid JSON")

type recentIDs struct {
	seen  map[string]bool
	order []string
}

func (r *recentIDs) add(id string, limit int) bool {
	if r.seen[id] {
		return false
	}
	if r.seen == nil {
		r.seen = make(map[string]bool)
	}
	r.seen[id] = true
	r.order = append(r.order, id)
	if len(r.order) > limit {
		delete(r.seen, r.order[0])
		r.order = r.order[1:]
	}
	return true
}

func (w *worker) initModules() {
	w.modules = make(map[string]Module)
	w.modWake = make(map[string]chan struct{})
	w.watched = make(map[string]time.Time)
	for _, name := range w.cfg.Modules {
		factory, ok := moduleFactories[name]
		if !ok || !moduleNameRe.MatchString(name) {
			log.Printf("module %q: unknown, skipped", name)
			continue
		}
		if _, dup := w.modules[name]; dup {
			continue
		}
		m := factory(w.cfg)
		if m == nil {
			log.Printf("module %q: not available on this machine, skipped", name)
			continue
		}
		w.modules[name] = m
		w.modWake[name] = make(chan struct{}, 1)
	}
}

func (w *worker) moduleNames() []string {
	names := make([]string, 0, len(w.modules))
	for name := range w.modules {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (w *worker) startModules(ctx context.Context) {
	for name, m := range w.modules {
		go w.moduleLoop(ctx, name, m)
	}
}

func (w *worker) markWatched(name string) {
	wake, ok := w.modWake[name]
	if !ok {
		return
	}
	now := time.Now()
	w.modMu.Lock()
	was := now.Sub(w.watched[name]) <= moduleWatchFor
	w.watched[name] = now
	w.modMu.Unlock()
	if !was {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
}

func (w *worker) requestResend(name string) {
	wake, ok := w.modWake[name]
	if !ok {
		return
	}
	w.modMu.Lock()
	if w.resend == nil {
		w.resend = make(map[string]bool)
	}
	w.resend[name] = true
	w.modMu.Unlock()
	select {
	case wake <- struct{}{}:
	default:
	}
}

func (w *worker) takeResend(name string) bool {
	w.modMu.Lock()
	defer w.modMu.Unlock()
	want := w.resend[name]
	delete(w.resend, name)
	return want
}

func (w *worker) isWatched(name string) bool {
	w.modMu.Lock()
	defer w.modMu.Unlock()
	return time.Since(w.watched[name]) <= moduleWatchFor
}

type modulePush struct {
	hash    [sha256.Size]byte
	gen     int64
	lastErr string
}

func (w *worker) moduleLoop(ctx context.Context, name string, m Module) {
	var st modulePush
	for {
		w.pushModule(ctx, name, m, &st)
		interval := moduleIdleInterval
		if w.isWatched(name) {
			interval = moduleWatchedInterval
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-w.modWake[name]:
			timer.Stop()
		case <-timer.C:
		}
	}
}

func (w *worker) pushModule(ctx context.Context, name string, m Module, st *modulePush) {
	gen := w.regGen.Load()
	sctx, cancel := context.WithTimeout(ctx, moduleSnapshotTimeout)
	data, err := m.Snapshot(sctx)
	cancel()
	if err == nil && !json.Valid(data) {
		err = errInvalidSnapshot
	}
	if err != nil {
		st.note(name, "snapshot failed: "+err.Error())
		return
	}
	sum := sha256.Sum256(data)
	if w.takeResend(name) {
		st.hash = [sha256.Size]byte{}
	}
	if sum == st.hash && gen == st.gen {
		return
	}
	pctx, pcancel := context.WithTimeout(ctx, 15*time.Second)
	err = w.client.PushModule(pctx, w.id(), name, data)
	pcancel()
	if err != nil {
		if ae, ok := err.(*apiError); ok && ae.Status == 404 {
			log.Println("server does not know us — re-registering")
			w.reregister(ctx, gen)
			return
		}
		if ctx.Err() == nil {
			st.note(name, "push failed: "+err.Error())
		}
		return
	}
	st.hash, st.gen, st.lastErr = sum, gen, ""
}

func (st *modulePush) note(name, msg string) {
	if msg == st.lastErr {
		return
	}
	st.lastErr = msg
	log.Printf("module %s: %s", name, msg)
}

func (w *worker) runModuleAction(a moduleAction) {
	w.modMu.Lock()
	fresh := w.actions.add(a.ID, recentActionIDs)
	w.modMu.Unlock()
	if !fresh {
		return
	}
	agentID := w.id()
	go func() {
		var res ModuleResult
		if m, ok := w.modules[a.Module]; ok {
			ctx, cancel := context.WithTimeout(context.Background(), moduleActionTimeout)
			res = m.Action(ctx, a.Payload)
			cancel()
		} else {
			res = ModuleResult{Message: "module " + a.Module + " is not enabled on this machine"}
		}
		if len(res.Message) > moduleMessageMax {
			res.Message = res.Message[:moduleMessageMax]
		}
		w.reportModuleResult(agentID, a, res)
	}()
}

func (w *worker) reportModuleResult(agentID string, a moduleAction, res ModuleResult) {
	for attempt := 0; attempt < 3; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		err := w.client.ModuleActionResult(ctx, agentID, a.Module, a.ID, res)
		cancel()
		if err == nil {
			return
		}
		if ae, ok := err.(*apiError); ok && ae.Status == 404 {
			return
		}
		log.Printf("module %s: action %s result report failed (attempt %d): %v", a.Module, a.ID, attempt+1, err)
		time.Sleep(moduleResultBackoff)
	}
}
