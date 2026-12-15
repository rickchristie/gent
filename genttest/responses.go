package genttest

import (
	"fmt"

	"github.com/rickchristie/gent"
	core "github.com/rickchristie/gent/internal/core"
)

type route struct {
	model string
	call  string
}

// ModelScript selects a sequential model script or one logical operation on that model.
type ModelScript struct {
	h     *Harness
	route route
}

// ForModel selects a role. Configure all responses before calling Runtime.
func (h *Harness) ForModel(id string) ModelScript {
	if id == "" {
		panic("genttest: a model needs a nonempty role")
	}
	return ModelScript{h, route{model: id}}
}

// ForCall selects an independent response sequence for one stable ModelCall.Id. Use it for
// concurrent calls. A model with keyed scripts never falls back to an unkeyed response.
func (m ModelScript) ForCall(id string) ModelScript {
	if id == "" {
		panic("genttest: a keyed script needs a nonempty call ID")
	}
	m.route.call = id
	return m
}

// Respond appends responses. An explicit empty script rejects every call.
func (m ModelScript) Respond(steps ...Step) {
	h := m.h
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.runtime != nil {
		panic("genttest: configure responses before calling Runtime")
	}
	for key := range h.scripts {
		if key.model == m.route.model && (key.call == "") != (m.route.call == "") {
			panic("genttest: use either sequential or keyed scripts for each model")
		}
	}
	h.scripts[m.route] = append(h.scripts[m.route], freeze(steps)...)
}

func freeze(steps Script) Script {
	script := make(Script, len(steps))
	for i, step := range steps {
		if step == nil {
			panic(fmt.Sprintf("genttest: script step %d is nil", i))
		}
		script[i] = step.scriptStep()
	}
	return script
}

// At counts model calls for this role and optional operation only.
func (m ModelScript) At(point Point) Control {
	if point.stage != "model call" {
		panic("genttest: model controls require BeforeModelCall")
	}
	point.route = m.route
	return m.h.At(point)
}

func (h *Harness) resolve(
	execCtx *gent.ExecutionContext, id, call string, progress *core.ModelProgress,
) (gent.Model, error) {
	key := route{model: id}
	script, ok := h.scripts[key]
	if !ok {
		key.call = call
		script, ok = h.scripts[key]
		if !ok {
			for k := range h.scripts {
				if k.model == id {
					return nil, fmt.Errorf("genttest: model %q has no script for call %q", id, call)
				}
			}
			return nil, fmt.Errorf("genttest: unregistered model %q for call %q", id, call)
		}
	}
	point := BeforeModelCall(1)
	point.route = route{id, call}
	if err := h.visit(execCtx.Context(), point, execCtx.RunId()); err != nil {
		return nil, err
	}
	index, err := key.position(execCtx)
	if err != nil {
		return nil, err
	}
	if index >= len(script) {
		return nil, fmt.Errorf("genttest: model %q exhausted %d responses before call %q",
			id, len(script), call)
	}
	step := script[index]
	switch v := step.(type) {
	case Answer, Refusal, ModelError:
	case ToolCall:
		if v.Result != nil || v.Err != nil {
			return nil, fmt.Errorf("genttest: supply tool %q through Config.ToolChain", v.Name)
		}
	default:
		return nil, fmt.Errorf("genttest: model %q step %d (%T) is only for Record", id, index, v)
	}
	model := newResponse(index, step)
	model.dispatch = &dispatch{
		h: h, key: key, codecs: execCtx.Codecs(), call: call, progress: progress,
	}
	return model, nil
}

// Only a small integer per configured sequence is checkpointed. Quoting both names makes
// separators inside either name unambiguous. Production runtimes never write these keys.
func (key route) stateKey() string {
	return fmt.Sprintf("genttest:responses:%q:%q", key.model, key.call)
}

func (key route) position(execCtx *gent.ExecutionContext) (int, error) {
	value, found, err := execCtx.CheckpointState(key.stateKey())
	if err != nil || !found {
		return 0, err
	}
	index, ok := value.(int)
	if !ok || index < 0 {
		return 0, fmt.Errorf("genttest: invalid position %v for %s", value, key.stateKey())
	}
	return index, nil
}

type modelRequest struct {
	model   string
	request *gent.ModelCallRequest
}

type dispatch struct {
	h        *Harness
	key      route
	codecs   *gent.CodecRegistry
	progress *core.ModelProgress
	call     string
}

// Record the actual request at dispatch. Gent saves the position with the completed event,
// so restoring an interrupted request still selects the same step.
func (d *dispatch) record(index int, request *gent.ModelCallRequest) error {
	next, err := d.codecs.Encode(index + 1)
	if err != nil {
		return err
	}
	if index > 0 {
		d.progress.Previous, err = d.codecs.Encode(index)
		if err != nil {
			return err
		}
	}
	d.progress.Name, d.progress.Value = d.key.stateKey(), next
	h := d.h
	h.mu.Lock()
	defer h.mu.Unlock()
	h.used[d.key] = max(h.used[d.key], index+1)
	h.requests = append(h.requests, modelRequest{d.key.model, request})
	return nil
}
