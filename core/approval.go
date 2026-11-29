package flow

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"sync"
	"time"
	"unicode/utf8"
)

// An approval is the human decision that lets ONE external side effect happen.
//
// The effect is identified by (tenant, actor, idempotency key). The first
// request under that identity fixes its binding — operation, target and the
// exact canonical parameters — and the policy version and expiry it is decided
// under. A later request under the same identity with a different operation,
// target or parameters fails (ErrBindingMismatch): one key, one effect. The
// effect executes at most once per identity, ever, across retries, duplicate
// triggers, restarts and policy changes; what executes is exactly the
// canonical parameters the human saw, decoded back from the digested bytes.
//
// Only a human principal decides, never the actor that would perform the
// effect, and only within the actor's tenant: a model can neither approve nor
// deny any approval, its own or another's.
//
// The ledger is an append-only, fsynced JSON-lines journal on local disk,
// exclusively locked by the one Gate that owns it, and replayed on open — so
// pending, approved and executed state survives crash and restart with no
// hosted scheduler. Every record is re-checked against the transition rules on
// replay, so a record that breaks a rule (a model's decision, a decision after
// expiry, a second execution) fails the open. The ledger is not signed: anyone
// who can write the file (mode 0600, the runner's own account) is trusted.

// PrincipalKind says what kind of identity acts. Only KindHuman may decide an
// approval; the kind is asserted by the caller's authenticated principal (IAM
// token, local identity), never by anything a step or a model emits.
type PrincipalKind string

const (
	KindHuman   PrincipalKind = "human"
	KindModel   PrincipalKind = "model"
	KindService PrincipalKind = "service"
)

func (k PrincipalKind) valid() bool {
	return k == KindHuman || k == KindModel || k == KindService
}

// Principal is an authenticated identity inside one tenant. ID and Tenant are
// canonical: lowercase printable ASCII with no spaces, so two spellings of one
// identity cannot slip past the not-your-own-action rule.
type Principal struct {
	ID     string        `json:"id"`
	Tenant string        `json:"tenant"`
	Kind   PrincipalKind `json:"kind"`
}

const (
	maxIdentLen  = 256     // principal ID, tenant
	maxFieldLen  = 1024    // key, operation, target, reason
	maxParamsLen = 1 << 20 // canonical params
)

func canonicalIdent(s string) bool {
	if s == "" || len(s) > maxIdentLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '!' || c > '~' || (c >= 'A' && c <= 'Z') {
			return false
		}
	}
	return true
}

func (p Principal) validate() error {
	if !canonicalIdent(p.ID) || !canonicalIdent(p.Tenant) || !p.Kind.valid() {
		return fmt.Errorf("%w: principal needs canonical id and tenant (lowercase printable ASCII) and kind human|model|service", ErrApprovalInvalid)
	}
	return nil
}

func validField(name, s string) error {
	if s == "" || len(s) > maxFieldLen || !utf8.ValidString(s) {
		return fmt.Errorf("%w: %s must be 1..%d bytes of UTF-8", ErrApprovalInvalid, name, maxFieldLen)
	}
	return nil
}

// Binding is what an approval is bound to.
type Binding struct {
	Operation     string        `json:"operation"`
	Tenant        string        `json:"tenant"`
	Actor         string        `json:"actor"`
	ActorKind     PrincipalKind `json:"actor_kind"`
	Target        string        `json:"target"`
	ParamsDigest  string        `json:"params_digest"`
	PolicyVersion string        `json:"policy_version"`
	ExpiresAt     time.Time     `json:"expires_at"`
}

// sameEffect reports whether two bindings describe the same effect, ignoring
// the policy version and expiry it is decided under.
func (b Binding) sameEffect(o Binding) bool {
	return b.Operation == o.Operation && b.Tenant == o.Tenant && b.Actor == o.Actor &&
		b.ActorKind == o.ActorKind && b.Target == o.Target && b.ParamsDigest == o.ParamsDigest
}

// ApprovalState is the lifecycle of one approval:
//
//	pending -> approved -> executing -> done | failed
//	pending -> denied
//
// pending and approved return to pending (a fresh decision) when the approval
// lapses or the policy version changes. denied, done and failed are terminal;
// executing is terminal for the gate until the effect reports its outcome.
type ApprovalState string

const (
	StatePending   ApprovalState = "pending"
	StateApproved  ApprovalState = "approved"
	StateDenied    ApprovalState = "denied"
	StateExecuting ApprovalState = "executing"
	StateDone      ApprovalState = "done"
	StateFailed    ApprovalState = "failed"
)

// Approval is one approval as recorded in the ledger.
type Approval struct {
	ID        string        `json:"id"`
	Key       string        `json:"key"`
	Binding   Binding       `json:"binding"`
	Params    string        `json:"params"` // canonical JSON the human is shown and the effect runs with
	State     ApprovalState `json:"state"`
	Approver  *Principal    `json:"approver,omitempty"`
	Reason    string        `json:"reason,omitempty"`
	DecidedAt time.Time     `json:"decided_at,omitzero"`
	UseBy     time.Time     `json:"use_by,omitzero"` // an approval must start executing before this
	Outcome   string        `json:"outcome,omitempty"`
}

func (a *Approval) clone() Approval {
	c := *a
	if a.Approver != nil {
		p := *a.Approver
		c.Approver = &p
	}
	return c
}

// EffectRequest asks the gate to let one effect run now.
type EffectRequest struct {
	// Key is the idempotency key of this effect: the same trigger retried, or
	// delivered twice, carries the same key and so resolves to the same approval.
	Key       string
	Operation string
	Target    string
	// Params are the exact parameters of the effect, as plain JSON values:
	// nil, bool, string, json.Number, Go numbers, []any and map[string]any.
	Params any
	// Actor is the authenticated principal that will perform the effect.
	Actor Principal
}

// ApprovedEffect is what an Effect executes: the operation, target and
// parameters a human approved, decoded from the digested canonical bytes (numbers
// are json.Number). Only the gate constructs one.
type ApprovedEffect struct {
	id, operation, target string
	params                any
	approver              Principal
}

func (a ApprovedEffect) ApprovalID() string  { return a.id }
func (a ApprovedEffect) Operation() string   { return a.operation }
func (a ApprovedEffect) Target() string      { return a.target }
func (a ApprovedEffect) Params() any         { return a.params }
func (a ApprovedEffect) Approver() Principal { return a.approver }

var (
	ErrApprovalInvalid   = errors.New("flow: invalid approval")
	ErrApprovalUnknown   = errors.New("flow: unknown approval")
	ErrApprovalForbidden = errors.New("flow: approval forbidden")
	ErrApprovalDenied    = errors.New("flow: approval denied")
	ErrApprovalExpired   = errors.New("flow: approval expired")
	ErrApprovalDecided   = errors.New("flow: approval already decided")
	ErrPolicyChanged     = errors.New("flow: approval policy version is not current")
	// ErrBindingMismatch: the key was already used for a different effect.
	ErrBindingMismatch = errors.New("flow: idempotency key reused for a different effect")
	// ErrAlreadyExecuted: the effect ran and reported success. Never again.
	ErrAlreadyExecuted = errors.New("flow: effect already executed")
	// ErrEffectFailed: the effect ran and reported failure. Reconcile with the
	// target, then retry under a new key if it should happen.
	ErrEffectFailed = errors.New("flow: effect failed")
	// ErrOutcomeUnknown: the effect was started but never reported an outcome
	// (crash mid-effect). It may or may not have happened: reconcile with the
	// target. The gate will not start it again.
	ErrOutcomeUnknown = errors.New("flow: effect outcome unknown")
	ErrLedgerCorrupt  = errors.New("flow: approval ledger corrupt")
	ErrLedgerLocked   = errors.New("flow: approval ledger is open in another process")
	// ErrGateBroken: a ledger write or sync failed; the gate refuses all work
	// until reopened, so memory never runs ahead of disk.
	ErrGateBroken = errors.New("flow: approval gate unusable after ledger write failure")
)

// PendingError is returned by Authorize when the effect is waiting for a human.
// A run that gets it stops before the effect; re-running with the same key
// after approval continues.
type PendingError struct{ Approval Approval }

func (e *PendingError) Error() string {
	return fmt.Sprintf("flow: approval %s pending for %s on %s", e.Approval.ID, e.Approval.Binding.Operation, e.Approval.Binding.Target)
}

// checkJSON accepts only plain JSON values with valid UTF-8 — no structs, whose
// unexported, `json:"-"` or omitempty fields would escape the digest, and no
// strings encoding/json would silently rewrite.
func checkJSON(v any, depth int) error {
	if depth > 64 {
		return errors.New("nested too deeply")
	}
	switch x := v.(type) {
	case nil, bool, json.Number, float64, float32, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return nil
	case string:
		if !utf8.ValidString(x) {
			return errors.New("string is not valid UTF-8")
		}
		return nil
	case []any:
		for _, e := range x {
			if err := checkJSON(e, depth+1); err != nil {
				return err
			}
		}
		return nil
	case map[string]any:
		for k, e := range x {
			if !utf8.ValidString(k) {
				return errors.New("key is not valid UTF-8")
			}
			if err := checkJSON(e, depth+1); err != nil {
				return err
			}
		}
		return nil
	default:
		return fmt.Errorf("unsupported type %T (use map[string]any, []any and scalars)", v)
	}
}

// CanonicalParams returns the canonical JSON of params and its SHA-256 digest.
// Canonical means encoding/json's output for plain JSON values: object keys
// sorted, no insignificant whitespace, numbers as encoding/json formats the Go
// value (json.Number verbatim). Another runtime must produce the same bytes to
// get the same digest; the digest binds bytes, not numeric meaning (1 ≠ 1.0).
func CanonicalParams(params any) (canon []byte, digest string, err error) {
	if err := checkJSON(params, 0); err != nil {
		return nil, "", fmt.Errorf("%w: params: %v", ErrApprovalInvalid, err)
	}
	canon, err = json.Marshal(params)
	if err != nil {
		return nil, "", fmt.Errorf("%w: params: %v", ErrApprovalInvalid, err)
	}
	if len(canon) > maxParamsLen {
		return nil, "", fmt.Errorf("%w: params exceed %d bytes", ErrApprovalInvalid, maxParamsLen)
	}
	sum := sha256.Sum256(canon)
	return canon, "sha256:" + hex.EncodeToString(sum[:]), nil
}

func decodeParams(canon string) (any, error) {
	dec := json.NewDecoder(bytes.NewReader([]byte(canon)))
	dec.UseNumber()
	var v any
	err := dec.Decode(&v)
	return v, err
}

// approvalID is the full SHA-256 of the effect's identity: tenant, actor and
// key, length-prefixed so field boundaries are unambiguous.
func approvalID(tenant, actor, key string) string {
	h := sha256.New()
	for _, f := range []string{tenant, actor, key} {
		fmt.Fprintf(h, "%d:%s;", len(f), f)
	}
	return "apr_" + hex.EncodeToString(h.Sum(nil))
}

// ledgerRecord is one line of the journal.
type ledgerRecord struct {
	Op       string     `json:"op"` // request | decision | execute | outcome
	ID       string     `json:"id"`
	Key      string     `json:"key,omitempty"`
	Binding  *Binding   `json:"binding,omitempty"`
	Params   string     `json:"params,omitempty"`
	Approver *Principal `json:"approver,omitempty"`
	Approved bool       `json:"approved,omitempty"`
	OK       bool       `json:"ok,omitempty"`
	Reason   string     `json:"reason,omitempty"`
	UseBy    time.Time  `json:"use_by,omitzero"`
	At       time.Time  `json:"at"`
}

// ledgerFile is the journal's file; *os.File in production.
type ledgerFile interface {
	io.ReadWriteSeeker
	Sync() error
	Truncate(int64) error
	Close() error
}

// Gate decides whether an external effect may run, and journals every request,
// decision, execution and outcome to its ledger. A ledger has one owner: the
// file is locked exclusively while a Gate has it open, so decisions from a UI
// or CLI go through the owning process, never a second Gate on the same file.
type Gate struct {
	mu            sync.Mutex
	f             ledgerFile
	size          int64
	broken        error
	approvals     map[string]*Approval
	policyVersion string
	ttl           time.Duration
	now           func() time.Time
}

// GateOption configures a Gate.
type GateOption func(*Gate)

// WithClock replaces the gate's clock (tests, deterministic replays).
func WithClock(now func() time.Time) GateOption { return func(g *Gate) { g.now = now } }

// OpenGate locks and opens (creating if needed) the ledger at path and replays
// it. policyVersion is the version in force now; ttl is how long a request
// stays decidable, and how long after a decision an approval stays usable. A
// torn final line — a crash mid-append — is cut; any other bad record fails.
func OpenGate(path, policyVersion string, ttl time.Duration, opts ...GateOption) (*Gate, error) {
	if err := validField("policy version", policyVersion); err != nil || ttl <= 0 {
		return nil, fmt.Errorf("%w: gate needs a policy version and a positive ttl", ErrApprovalInvalid)
	}
	f, err := openLedger(path)
	if err != nil {
		return nil, err
	}
	g := &Gate{f: f, approvals: map[string]*Approval{}, policyVersion: policyVersion, ttl: ttl, now: time.Now}
	for _, o := range opts {
		o(g)
	}
	if err := g.replay(); err != nil {
		f.Close()
		return nil, err
	}
	return g, nil
}

func (g *Gate) replay() error {
	data, err := io.ReadAll(g.f)
	if err != nil {
		return fmt.Errorf("flow: read approval ledger: %w", err)
	}
	complete := data
	if i := bytes.LastIndexByte(data, '\n'); i+1 != len(data) {
		complete = data[:i+1] // torn tail from a crash mid-append
		if err := g.f.Truncate(int64(len(complete))); err != nil {
			return fmt.Errorf("flow: truncate torn approval ledger tail: %w", err)
		}
	}
	sc := bufio.NewScanner(bytes.NewReader(complete))
	sc.Buffer(make([]byte, 64*1024), 4*maxParamsLen)
	for n := 1; sc.Scan(); n++ {
		var r ledgerRecord
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			return fmt.Errorf("%w: line %d: %v", ErrLedgerCorrupt, n, err)
		}
		if err := g.apply(r); err != nil {
			return fmt.Errorf("%w: line %d: %v", ErrLedgerCorrupt, n, err)
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("%w: %v", ErrLedgerCorrupt, err)
	}
	g.size = int64(len(complete))
	return nil
}

// apply folds one record into memory. It is the single transition function,
// used both on replay and after a live append, so the journal and the running
// gate cannot disagree about what a record means.
func (g *Gate) apply(r ledgerRecord) error {
	a := g.approvals[r.ID]
	switch r.Op {
	case "request":
		b := r.Binding
		if b == nil || approvalID(b.Tenant, b.Actor, r.Key) != r.ID {
			return errors.New("request record does not match its id")
		}
		if _, digest, err := CanonicalParams(mustDecode(r.Params)); err != nil || digest != b.ParamsDigest {
			return errors.New("request params do not match their digest")
		}
		if a != nil {
			if a.State != StatePending && a.State != StateApproved {
				return fmt.Errorf("re-request of %s approval", a.State)
			}
			if !a.Binding.sameEffect(*b) {
				return errors.New("re-request for a different effect")
			}
		}
		g.approvals[r.ID] = &Approval{ID: r.ID, Key: r.Key, Binding: *b, Params: r.Params, State: StatePending}
	case "decision":
		if a == nil || a.State != StatePending || r.Approver == nil {
			return errors.New("decision on non-pending approval")
		}
		if err := mayDecide(a.Binding, *r.Approver); err != nil {
			return err
		}
		if !r.At.Before(a.Binding.ExpiresAt) {
			return errors.New("decision after expiry")
		}
		ap := *r.Approver
		a.State, a.Approver, a.Reason, a.DecidedAt, a.UseBy = StateDenied, &ap, r.Reason, r.At, time.Time{}
		if r.Approved {
			a.State, a.UseBy = StateApproved, r.UseBy
		}
	case "execute":
		if a == nil || a.State != StateApproved || !r.At.Before(a.UseBy) {
			return errors.New("execute of an approval that is not approved and unexpired")
		}
		a.State = StateExecuting
	case "outcome":
		if a == nil || a.State != StateExecuting {
			return errors.New("outcome for an effect that is not executing")
		}
		a.State, a.Outcome = StateFailed, r.Reason
		if r.OK {
			a.State = StateDone
		}
	default:
		return fmt.Errorf("unknown op %q", r.Op)
	}
	return nil
}

func mustDecode(canon string) any {
	v, err := decodeParams(canon)
	if err != nil {
		return func() {} // rejected by CanonicalParams
	}
	return v
}

// append writes one record, fsyncs it, then applies it. A record takes effect
// only once it is on disk. On any write or sync failure the gate refuses all
// further work until reopened, so a fragment is never followed by another
// record and memory never runs ahead of disk; reopening cuts the torn fragment
// and replays whatever complete records reached the disk.
func (g *Gate) append(r ledgerRecord) error {
	line, err := json.Marshal(r)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	if _, err := g.f.Seek(g.size, io.SeekStart); err != nil {
		g.broken = err
		return fmt.Errorf("%w: %v", ErrGateBroken, err)
	}
	if _, err := g.f.Write(line); err != nil {
		g.broken = err
		return fmt.Errorf("%w: %v", ErrGateBroken, err)
	}
	if err := g.f.Sync(); err != nil {
		g.broken = err
		return fmt.Errorf("%w: %v", ErrGateBroken, err)
	}
	g.size += int64(len(line))
	return g.apply(r)
}

// mayDecide is the separation-of-duties rule: a decision comes from a human in
// the actor's tenant who is not the actor.
func mayDecide(b Binding, approver Principal) error {
	if err := approver.validate(); err != nil {
		return err
	}
	if approver.Kind != KindHuman {
		return fmt.Errorf("%w: only a human may decide an approval, not a %s", ErrApprovalForbidden, approver.Kind)
	}
	if approver.ID == b.Actor {
		return fmt.Errorf("%w: %s cannot decide its own action", ErrApprovalForbidden, approver.ID)
	}
	if approver.Tenant != b.Tenant {
		return fmt.Errorf("%w: approver is not in tenant %s", ErrApprovalForbidden, b.Tenant)
	}
	return nil
}

func (g *Gate) usable() error {
	if g.broken != nil {
		return fmt.Errorf("%w: %v", ErrGateBroken, g.broken)
	}
	return nil
}

// Close unlocks and closes the ledger.
func (g *Gate) Close() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.f.Close()
}

// Authorize lets the described effect run now, or says why not. On success
// the effect is journaled as executing and the caller MUST run exactly the
// returned ApprovedEffect, then report with Complete. Otherwise it returns a
// *PendingError (a human must decide; the request is journaled),
// ErrApprovalDenied, ErrBindingMismatch, ErrAlreadyExecuted, ErrEffectFailed,
// ErrOutcomeUnknown or a validation error. An approval that lapsed, or was made
// under a policy version no longer in force, goes back to pending for a fresh
// human decision on the same effect.
func (g *Gate) Authorize(req EffectRequest) (ApprovedEffect, error) {
	for _, f := range [][2]string{{"key", req.Key}, {"operation", req.Operation}, {"target", req.Target}} {
		if err := validField(f[0], f[1]); err != nil {
			return ApprovedEffect{}, err
		}
	}
	if err := req.Actor.validate(); err != nil {
		return ApprovedEffect{}, err
	}
	canon, digest, err := CanonicalParams(req.Params)
	if err != nil {
		return ApprovedEffect{}, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := g.usable(); err != nil {
		return ApprovedEffect{}, err
	}
	b := Binding{
		Operation: req.Operation, Tenant: req.Actor.Tenant, Actor: req.Actor.ID, ActorKind: req.Actor.Kind,
		Target: req.Target, ParamsDigest: digest, PolicyVersion: g.policyVersion,
	}
	id := approvalID(b.Tenant, b.Actor, req.Key)
	now := g.now().UTC()
	if a := g.approvals[id]; a != nil {
		if a.Key != req.Key || !a.Binding.sameEffect(b) {
			return ApprovedEffect{}, fmt.Errorf("%w: %s", ErrBindingMismatch, id)
		}
		current := a.Binding.PolicyVersion == g.policyVersion
		switch a.State {
		case StateDenied:
			return ApprovedEffect{}, fmt.Errorf("%w: %s by %s: %s", ErrApprovalDenied, id, a.Approver.ID, a.Reason)
		case StateDone:
			return ApprovedEffect{}, fmt.Errorf("%w: %s", ErrAlreadyExecuted, id)
		case StateFailed:
			return ApprovedEffect{}, fmt.Errorf("%w: %s: %s", ErrEffectFailed, id, a.Outcome)
		case StateExecuting:
			return ApprovedEffect{}, fmt.Errorf("%w: %s", ErrOutcomeUnknown, id)
		case StateApproved:
			if current && now.Before(a.UseBy) {
				if err := g.append(ledgerRecord{Op: "execute", ID: id, At: now}); err != nil {
					return ApprovedEffect{}, err
				}
				params, err := decodeParams(a.Params)
				if err != nil {
					return ApprovedEffect{}, err
				}
				return ApprovedEffect{id: id, operation: a.Binding.Operation, target: a.Binding.Target, params: params, approver: *a.Approver}, nil
			}
		case StatePending:
			if current && now.Before(a.Binding.ExpiresAt) {
				return ApprovedEffect{}, &PendingError{Approval: a.clone()}
			}
		}
	}
	b.ExpiresAt = now.Add(g.ttl)
	if err := g.append(ledgerRecord{Op: "request", ID: id, Key: req.Key, Binding: &b, Params: string(canon), At: now}); err != nil {
		return ApprovedEffect{}, err
	}
	return ApprovedEffect{}, &PendingError{Approval: g.approvals[id].clone()}
}

// Complete records the outcome of an effect Authorize released. err == nil
// means it succeeded; otherwise its message is kept as the failure.
func (g *Gate) Complete(id string, effectErr error) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := g.usable(); err != nil {
		return err
	}
	a := g.approvals[id]
	if a == nil || a.State != StateExecuting {
		return fmt.Errorf("%w: %s is not executing", ErrApprovalInvalid, id)
	}
	r := ledgerRecord{Op: "outcome", ID: id, OK: effectErr == nil, At: g.now().UTC()}
	if effectErr != nil {
		r.Reason = truncate(effectErr.Error(), maxFieldLen)
	}
	return g.append(r)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// Approve records a human's approval. Approve and Deny refuse a model, a
// service, the actor itself, another tenant, a lapsed approval, or one bound to
// a policy version that is no longer in force.
func (g *Gate) Approve(id string, approver Principal, reason string) error {
	return g.decide(id, approver, true, reason)
}

// Deny records a human's denial; the effect will never run under this key.
func (g *Gate) Deny(id string, approver Principal, reason string) error {
	return g.decide(id, approver, false, reason)
}

func (g *Gate) decide(id string, approver Principal, approved bool, reason string) error {
	if len(reason) > maxFieldLen || !utf8.ValidString(reason) {
		return fmt.Errorf("%w: reason must be at most %d bytes of UTF-8", ErrApprovalInvalid, maxFieldLen)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := g.usable(); err != nil {
		return err
	}
	a := g.approvals[id]
	if a == nil {
		return fmt.Errorf("%w: %s", ErrApprovalUnknown, id)
	}
	if err := mayDecide(a.Binding, approver); err != nil {
		return err
	}
	if a.State != StatePending {
		return fmt.Errorf("%w: %s is %s", ErrApprovalDecided, id, a.State)
	}
	if a.Binding.PolicyVersion != g.policyVersion {
		return fmt.Errorf("%w: bound to %s, in force %s", ErrPolicyChanged, a.Binding.PolicyVersion, g.policyVersion)
	}
	now := g.now().UTC()
	if !now.Before(a.Binding.ExpiresAt) {
		return fmt.Errorf("%w: %s at %s", ErrApprovalExpired, id, a.Binding.ExpiresAt.Format(time.RFC3339))
	}
	ap := approver
	r := ledgerRecord{Op: "decision", ID: id, Approver: &ap, Approved: approved, Reason: reason, At: now}
	if approved {
		r.UseBy = now.Add(g.ttl)
	}
	return g.append(r)
}

// Get returns a copy of one approval.
func (g *Gate) Get(id string) (Approval, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	a, ok := g.approvals[id]
	if !ok {
		return Approval{}, false
	}
	return a.clone(), true
}

// Pending lists the approvals a human can decide now in one tenant: pending,
// unexpired and bound to the policy in force, soonest expiry first. This is
// what a restarted runner shows to recover interrupted work. Approvals that
// lapsed or predate the policy reappear when their trigger runs again.
func (g *Gate) Pending(tenant string) []Approval {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	var out []Approval
	for _, a := range g.approvals {
		if a.State == StatePending && a.Binding.Tenant == tenant &&
			a.Binding.PolicyVersion == g.policyVersion && now.Before(a.Binding.ExpiresAt) {
			out = append(out, a.clone())
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Binding.ExpiresAt.Equal(out[j].Binding.ExpiresAt) {
			return out[i].Binding.ExpiresAt.Before(out[j].Binding.ExpiresAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Effect is a graph node with an external side effect (a payment, an email, a
// write to a third-party system). It has no Run: the only way to execute it is
// Execute with an ApprovedEffect, which only the Gate constructs, so the
// scheduler cannot run it — and a wrapper cannot pass it off as a plain Step —
// without a human approval. Spec derives the operation, target and exact
// parameters from the node's inputs; Execute must act on the ApprovedEffect
// alone. Add it to a graph with AddEffect.
type Effect interface {
	ID() string
	Ins() []Port
	Outs() []Port
	Spec(in Inputs) (EffectSpec, error)
	Execute(ctx context.Context, approved ApprovedEffect) (Outputs, error)
}

// EffectSpec is what an Effect node is about to do.
type EffectSpec struct {
	Operation string
	Target    string
	Params    any
}
