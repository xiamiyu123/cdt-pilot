package extensions

import (
	"context"
	"net/http"
)

type GuardFunc func(http.HandlerFunc) http.Handler

// PilotModule adapts a cohesive pilot subsystem as an independently toggleable extension.
type PilotModule struct {
	meta     Metadata
	register func(mux *http.ServeMux, guard GuardFunc)
	tick     func(context.Context) error
}

func NewPilotModule(meta Metadata, register func(mux *http.ServeMux, guard GuardFunc), tick func(context.Context) error) *PilotModule {
	return &PilotModule{meta: meta, register: register, tick: tick}
}

func (m *PilotModule) Meta() Metadata { return m.meta }

func (m *PilotModule) RegisterRoutes(mux *http.ServeMux, require func(scope string, next http.Handler) http.Handler, isEnabled func(context.Context) bool) {
	if m.register == nil {
		return
	}
	guard := func(next http.HandlerFunc) http.Handler {
		return require("admin", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !isEnabled(r.Context()) {
				writeError(w, http.StatusNotFound, "extension_disabled", m.meta.Name+" 扩展尚未启用")
				return
			}
			next(w, r)
		}))
	}
	m.register(mux, guard)
}

func (m *PilotModule) Tick(ctx context.Context) error {
	if m.tick == nil {
		return nil
	}
	return m.tick(ctx)
}
