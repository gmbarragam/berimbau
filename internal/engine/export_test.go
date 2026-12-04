package engine

import "berimbau/internal/event"

// SetHook makes e call f at each named point of a tick or a command. A test panics in
// f to crash there, or acts as another process there.
func SetHook(e *Engine, f func(point string)) { e.hook = f }

// DisableLock lets several engines in one test act at once.
func DisableLock(e *Engine) { e.noLock = true }

// ActorOf is who e writes commands as, and from which checkout.
func ActorOf(e *Engine) event.Actor { return e.d.Actor }
