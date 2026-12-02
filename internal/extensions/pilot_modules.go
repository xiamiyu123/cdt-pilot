package extensions

import (
	"context"
	"errors"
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

// CompositeExtension wraps a primary Extension (such as *DDNSExtension) with
// additional downstream routes and periodic tick work under the same extension ID.
type CompositeExtension struct {
	inner         Extension
	extraRegister func(mux *http.ServeMux, guard GuardFunc)
	extraTick     func(context.Context) error
}

func WrapExtension(inner Extension, extraRegister func(mux *http.ServeMux, guard GuardFunc), extraTick func(context.Context) error) Extension {
	return &CompositeExtension{
		inner:         inner,
		extraRegister: extraRegister,
		extraTick:     extraTick,
	}
}

func (c *CompositeExtension) Meta() Metadata { return c.inner.Meta() }

func (c *CompositeExtension) SetLifecycleContext(wrap func(context.Context) (context.Context, context.CancelFunc)) {
	if la, ok := c.inner.(lifecycleAware); ok {
		la.SetLifecycleContext(wrap)
	}
}

func (c *CompositeExtension) RegisterRoutes(mux *http.ServeMux, require func(scope string, next http.Handler) http.Handler, isEnabled func(context.Context) bool) {
	c.inner.RegisterRoutes(mux, require, isEnabled)
	if c.extraRegister == nil {
		return
	}
	guard := func(next http.HandlerFunc) http.Handler {
		return require("admin", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !isEnabled(r.Context()) {
				writeError(w, http.StatusNotFound, "extension_disabled", c.inner.Meta().Name+" 扩展尚未启用")
				return
			}
			next(w, r)
		}))
	}
	c.extraRegister(mux, guard)
}

func (c *CompositeExtension) Tick(ctx context.Context) error {
	err1 := c.inner.Tick(ctx)
	var err2 error
	if c.extraTick != nil {
		err2 = c.extraTick(ctx)
	}
	return errors.Join(err1, err2)
}
