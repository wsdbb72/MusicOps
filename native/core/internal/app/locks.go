package app

import (
	"context"
	"sync"
)

// keyedMutex is one per-key mutex; refs lets the map drop idle entries so a
// long-lived process does not keep one lock object per historical job id.
type keyedMutex struct {
	mu   sync.Mutex
	refs int
}

// lockKey serializes work for one logical key (job id, base playlist job id).
func (a *App) lockKey(key string) func() {
	a.keyedMu.Lock()
	if a.keyedLocks == nil {
		a.keyedLocks = map[string]*keyedMutex{}
	}
	lock := a.keyedLocks[key]
	if lock == nil {
		lock = &keyedMutex{}
		a.keyedLocks[key] = lock
	}
	lock.refs++
	a.keyedMu.Unlock()
	lock.mu.Lock()
	return func() {
		lock.mu.Unlock()
		a.keyedMu.Lock()
		lock.refs--
		if lock.refs == 0 && a.keyedLocks[key] == lock {
			delete(a.keyedLocks, key)
		}
		a.keyedMu.Unlock()
	}
}

// initLifecycle creates the App-wide cancellable context used by background
// work; Close cancels it so long-running goroutines stop before Pebble closes.
func (a *App) initLifecycle() {
	a.lifeMu.Lock()
	if a.lifeCtx == nil {
		a.lifeCtx, a.lifeCancel = context.WithCancel(context.Background())
	}
	a.lifeMu.Unlock()
}

func (a *App) lifecycleContext() context.Context {
	a.lifeMu.Lock()
	defer a.lifeMu.Unlock()
	if a.lifeCtx == nil {
		a.lifeCtx, a.lifeCancel = context.WithCancel(context.Background())
	}
	return a.lifeCtx
}

func (a *App) cancelLifecycle() {
	a.lifeMu.Lock()
	cancel := a.lifeCancel
	a.lifeMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (a *App) startBackgroundContext(name string, fn func(context.Context)) {
	if a == nil || fn == nil {
		return
	}
	ctx := a.lifecycleContext()
	a.backgroundMu.Lock()
	if a.backgroundActive == nil {
		a.backgroundActive = map[string]int{}
	}
	a.backgroundActive[name]++
	a.backgroundMu.Unlock()
	a.background.Add(1)
	go func() {
		defer func() {
			a.backgroundMu.Lock()
			a.backgroundActive[name]--
			if a.backgroundActive[name] <= 0 {
				delete(a.backgroundActive, name)
			}
			a.backgroundMu.Unlock()
			a.background.Done()
		}()
		fn(ctx)
	}()
}
