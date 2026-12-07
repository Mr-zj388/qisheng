package models

import (
	"sync"
	"time"

	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
)

const (
	circuitFailureLimit = 5
	circuitCooldown     = 30 * time.Second
)

type circuits struct {
	mu        sync.Mutex
	providers map[string]*providerCircuit
}

type providerCircuit struct {
	failures int
	openedAt time.Time
	probing  bool
}

type chatOutcome uint8

const (
	chatAbandoned chatOutcome = iota
	chatSucceeded
	chatRetryableFailure
	chatPermanentFailure
)

func (c *circuits) begin(id string, system bool) (func(chatOutcome), error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	gate := c.providers[id]
	if gate == nil {
		if c.providers == nil {
			c.providers = make(map[string]*providerCircuit)
		}
		gate = &providerCircuit{}
		c.providers[id] = gate
	}
	probe := gate.state(time.Now()) == modelsv1.CircuitState_CIRCUIT_STATE_PROBE_READY
	if !gate.openedAt.IsZero() && !probe {
		if system {
			return nil, errCircuitOpen
		}
		// 用户照常请求。冷却与试探仍由熔断器管理。
		return func(chatOutcome) {}, nil
	}
	gate.probing = probe
	return func(outcome chatOutcome) { c.finish(id, gate, probe, outcome) }, nil
}

func (c *circuits) state(id string) modelsv1.CircuitState {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.providers[id].state(time.Now())
}

func (c *circuits) finish(id string, gate *providerCircuit, probe bool, outcome chatOutcome) {
	c.mu.Lock()
	defer c.mu.Unlock()
	// 旧请求的结果不能覆盖一次已经完成的试探。
	if c.providers[id] != gate {
		return
	}
	if probe {
		gate.probing = false
		switch outcome {
		case chatSucceeded:
			delete(c.providers, id)
		case chatRetryableFailure, chatPermanentFailure:
			gate.openedAt = time.Now()
		}
		return
	}
	if !gate.openedAt.IsZero() {
		return
	}
	switch outcome {
	case chatSucceeded, chatPermanentFailure:
		gate.failures = 0
	case chatRetryableFailure:
		gate.failures++
		if gate.failures == circuitFailureLimit {
			gate.openedAt = time.Now()
		}
	}
}

func (gate *providerCircuit) state(now time.Time) modelsv1.CircuitState {
	switch {
	case gate == nil || gate.openedAt.IsZero():
		return modelsv1.CircuitState_CIRCUIT_STATE_CLOSED
	case gate.probing:
		return modelsv1.CircuitState_CIRCUIT_STATE_PROBING
	case now.Sub(gate.openedAt) >= circuitCooldown:
		return modelsv1.CircuitState_CIRCUIT_STATE_PROBE_READY
	default:
		return modelsv1.CircuitState_CIRCUIT_STATE_OPEN
	}
}
