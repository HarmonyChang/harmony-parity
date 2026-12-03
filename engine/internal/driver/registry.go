package driver

import (
	"fmt"
	"sort"
	"sync"

	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
)

type Registry struct {
	mu         sync.RWMutex
	connectors map[model.Dialect]Connector
}

func NewRegistry() *Registry {
	return &Registry{
		connectors: make(map[model.Dialect]Connector),
	}
}

func (r *Registry) Register(c Connector) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.connectors[c.Dialect()] = c
}

func (r *Registry) Get(d model.Dialect) (Connector, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	c, ok := r.connectors[d]
	if !ok {
		return nil, fmt.Errorf("未注册数据库驱动: %s", d)
	}
	return c, nil
}

func (r *Registry) Dialects() []model.Dialect {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]model.Dialect, 0, len(r.connectors))
	for d := range r.connectors {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}
