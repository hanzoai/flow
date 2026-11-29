package flow

import (
	"context"
	"errors"
	"fmt"
	"sort"
)

// Scheduler is THE one scheduler. It runs any Graph in any Mode by delegating each
// step's execution to the Mode's Backend. The topology walk — dependency order,
// gathering each step's inputs from upstream output ports, propagating outputs — is
// identical for every mode and every value domain. That single walk, curried over
// (value-domain, Mode), is the whole platform's execution model.
type Scheduler struct {
	backends map[Mode]Backend
	gate     *Gate
}

// New builds a scheduler over the given backends (one per Mode). InProcess is
// always available as a fallback so a scheduler is never empty.
func New(backends ...Backend) *Scheduler {
	s := &Scheduler{backends: map[Mode]Backend{InProcess: inProcess{}}}
	for _, b := range backends {
		s.backends[b.Mode()] = b
	}
	return s
}

// RunIdentity is who a run acts as, which graph revision it runs and its
// idempotency key. It comes from the authenticated trigger (IAM token, local
// identity, the schedule's service principal) and the pinned revision, never
// from graph data. Key is stable across retries and duplicate deliveries of the
// same trigger. A trigger pins its graph revision: a retry that runs a newer
// revision is a different effect and asks for a new approval.
type RunIdentity struct {
	Graph string // graph revision ID
	Key   string
	Actor Principal
}

type runIdentityKey struct{}

// WithRunIdentity attaches the run's identity to ctx for Run.
func WithRunIdentity(ctx context.Context, id RunIdentity) context.Context {
	return context.WithValue(ctx, runIdentityKey{}, id)
}

// ErrUngatedEffect: an Effect was reached with no gate or no run identity.
var ErrUngatedEffect = errors.New("flow: effect needs an approval gate and a run identity")

// WithGate makes the scheduler authorize every Effect through g.
func (s *Scheduler) WithGate(g *Gate) *Scheduler {
	s.gate = g
	return s
}

// effectKey is the approval key of one Effect node in one run: graph revision,
// run key and node ID, length-prefixed so no two triples share a key.
func effectKey(graph, run, node string) string {
	return fmt.Sprintf("%d:%s;%d:%s;%d:%s", len(graph), graph, len(run), run, len(node), node)
}

// runEffect authorizes one Effect through the gate and executes exactly what
// was approved, journaling its receipt. An effect that already succeeded is
// not executed again: its recorded receipt is emitted, so the graph resumes.
func (s *Scheduler) runEffect(ctx context.Context, nodeID string, e Effect, in Inputs) (Outputs, error) {
	id, ok := ctx.Value(runIdentityKey{}).(RunIdentity)
	if s.gate == nil || !ok || id.Graph == "" || id.Key == "" {
		return nil, ErrUngatedEffect
	}
	spec, err := e.Spec(in)
	if err != nil {
		return nil, err
	}
	approved, err := s.gate.Authorize(EffectRequest{
		Key:       effectKey(id.Graph, id.Key, nodeID),
		Operation: spec.Operation, Target: spec.Target, Params: spec.Params, Actor: id.Actor,
	})
	var done *ExecutedError
	if errors.As(err, &done) {
		return e.Emit(done.Receipt)
	}
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil { // cancelled before anything was attempted
		return nil, errors.Join(err, s.gate.Complete(approved, nil, ErrNotPerformed))
	}
	receipt, runErr := s.execute(ctx, e, approved)
	if err := s.gate.Complete(approved, receipt, runErr); err != nil {
		return nil, errors.Join(runErr, err)
	}
	if runErr != nil {
		return nil, runErr
	}
	canon, err := canonicalJSON(receipt)
	if err != nil {
		return nil, err
	}
	recorded, err := decodeCanonical(string(canon))
	if err != nil {
		return nil, err
	}
	return e.Emit(recorded) // the same form a resumed run receives
}

// execute runs the effect; if it does not return — a panic, or
// runtime.Goexit — the effect is released as of unknown outcome (a human must
// reconcile and Resolve it) and the panic or exit continues.
func (s *Scheduler) execute(ctx context.Context, e Effect, ae ApprovedEffect) (receipt any, err error) {
	returned := false
	defer func() {
		if !returned {
			s.gate.abandon(ae)
		}
	}()
	receipt, err = e.Execute(ctx, ae)
	returned = true
	return receipt, err
}

// Run executes g in the given mode and returns the outputs of the graph's terminal
// steps (steps whose output ports feed no edge), keyed "stepID.portName". The
// caller supplies the graph's source inputs keyed the same way for unwired input
// ports. Run validates first, so a malformed graph fails before any step executes.
func (s *Scheduler) Run(ctx context.Context, g *Graph, mode Mode, in map[string]Value) (map[string]Value, error) {
	backend, ok := s.backends[mode]
	if !ok {
		return nil, fmt.Errorf("flow: no backend for %s", mode)
	}
	if err := g.Validate(); err != nil {
		return nil, err
	}
	order, err := g.topoOrder()
	if err != nil {
		return nil, err
	}

	// wires[to] = the upstream (from) that feeds input port `to`.
	wires := make(map[PortRef]PortRef, len(g.edges))
	fed := make(map[PortRef]bool, len(g.edges)) // output ports that feed some edge
	for _, e := range g.edges {
		wires[e.To] = e.From
		fed[e.From] = true
	}

	// produced[stepID.port] = value emitted by that output port.
	produced := make(map[string]Value)
	for _, id := range order {
		step := g.steps[id]
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		stepIn := make(Inputs, len(step.Ins()))
		for _, p := range step.Ins() {
			ref := PortRef{Step: id, Port: p.Name}
			if up, wired := wires[ref]; wired {
				stepIn[p.Name] = produced[key(up)]
			} else if v, ok := in[key(ref)]; ok {
				stepIn[p.Name] = v // graph source input
			}
		}
		var out Outputs
		switch n := step.(type) {
		case Effect:
			out, err = s.runEffect(ctx, id, n, stepIn)
		case Step:
			out, err = backend.Exec(ctx, n, stepIn)
		}
		if err != nil {
			return nil, fmt.Errorf("flow: step %q: %w", id, err)
		}
		for _, p := range step.Outs() {
			if v, ok := out[p.Name]; ok {
				produced[key(PortRef{Step: id, Port: p.Name})] = v
			}
		}
	}

	// Result = every produced output port that feeds no downstream edge (the leaves).
	result := make(map[string]Value)
	for _, id := range order {
		for _, p := range g.steps[id].Outs() {
			ref := PortRef{Step: id, Port: p.Name}
			if v, ok := produced[key(ref)]; ok && !fed[ref] {
				result[key(ref)] = v
			}
		}
	}
	return result, nil
}

func key(r PortRef) string { return r.Step + "." + r.Port }

// sortedZero returns the zero-indegree IDs in sorted order (deterministic scheduling).
func sortedZero(indeg map[string]int) []string {
	var z []string
	for id, d := range indeg {
		if d == 0 {
			z = append(z, id)
		}
	}
	sort.Strings(z)
	return z
}

// insertSorted keeps the ready queue sorted so topological order is deterministic.
func insertSorted(q []string, id string) []string {
	i := sort.SearchStrings(q, id)
	q = append(q, "")
	copy(q[i+1:], q[i:])
	q[i] = id
	return q
}
