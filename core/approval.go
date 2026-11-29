package flow

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"sync"
	"time"
)

// An approval is the human decision that lets ONE external side effect happen.
// It is bound to everything that makes the effect what it is — operation, actor,
// tenant, target, a digest of the exact parameters, an expiry and the policy
// version in force — so it cannot be replayed against a different effect, a
// different tenant, changed parameters, a newer policy or after it lapses. It
// is single use: the grant is consumed (durably, before the effect runs) the
// first time the effect is authorized, so a retried or duplicated trigger can
// never fire the effect a second time on the same approval.
//
// Only a human principal decides, and never the principal that would perform
// the effect: a model can neither approve nor deny, and nobody approves their
// own action. The gate's ledger is an append-only, fsynced journal on local
// disk, so pending, approved and consumed approvals survive a crash or restart
// with no hosted scheduler — the local runner replays the journal on open.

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

// Principal is an authenticated identity inside one tenant.
type Principal struct {
	ID     string        `json:"id"`
	Tenant string        `json:"tenant"`
	Kind   PrincipalKind `json:"kind"`
}

func (p Principal) validate() error {
	if p.ID == "" || p.Tenant == "" || !p.Kind.valid() {
		return fmt.Errorf("%w: principal needs id, tenant and kind human|model|service", ErrApprovalInvalid)
	}
	return nil
}

// Binding is what an approval is bound to. Every field is part of the
// approval's identity: change any of them and it is a different approval.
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

// ApprovalState is the lifecycle of one approval. Consumed is terminal and
// means the effect was authorized to run; Denied is terminal.
type ApprovalState string

const (
	StatePending  ApprovalState = "pending"
	StateApproved ApprovalState = "approved"
	StateDenied   ApprovalState = "denied"
	StateConsumed ApprovalState = "consumed"
)

// Approval is one approval as recorded in the ledger.
type Approval struct {
	ID        string        `json:"id"`
	Key       string        `json:"key"`
	Binding   Binding       `json:"binding"`
	State     ApprovalState `json:"state"`
	Approver  *Principal    `json:"approver,omitempty"`
	Reason    string        `json:"reason,omitempty"`
	DecidedAt time.Time     `json:"decided_at,omitzero"`
}

// EffectRequest asks the gate to let one effect run now.
type EffectRequest struct {
	// Key is the idempotency key of this effect: the same trigger retried, or
	// delivered twice, carries the same key and so resolves to the same approval.
	Key       string
	Operation string
	Target    string
	// Params are the exact parameters the effect will use. They are
	// canonicalized (sorted keys, normalized numbers) and digested.
	Params any
	// Actor is the authenticated principal that will perform the effect.
	Actor Principal
}

var (
	// ErrApprovalInvalid: the request or decision is malformed.
	ErrApprovalInvalid = errors.New("flow: invalid approval")
	// ErrApprovalUnknown: no approval with that ID.
	ErrApprovalUnknown = errors.New("flow: unknown approval")
	// ErrApprovalForbidden: this principal may not decide this approval.
	ErrApprovalForbidden = errors.New("flow: approval forbidden")
	// ErrApprovalDenied: a human denied the effect; it will not run.
	ErrApprovalDenied = errors.New("flow: approval denied")
	// ErrApprovalExpired: the approval lapsed before it was decided.
	ErrApprovalExpired = errors.New("flow: approval expired")
	// ErrApprovalDecided: the approval was already decided.
	ErrApprovalDecided = errors.New("flow: approval already decided")
	// ErrPolicyChanged: the approval was bound to a policy version no longer in force.
	ErrPolicyChanged = errors.New("flow: approval policy version is not current")
	// ErrAlreadyExecuted: the approval was consumed — the effect was already
	// authorized once. Reconcile with the target instead of running it again.
	ErrAlreadyExecuted = errors.New("flow: effect already executed under this approval")
	// ErrLedgerCorrupt: the journal holds a record that is not a valid transition.
	ErrLedgerCorrupt = errors.New("flow: approval ledger corrupt")
)

// PendingError is returned by Authorize when the effect is waiting for a human.
// It carries the approval to show the approver. A run that gets it stops before
// the effect; re-running with the same key after approval continues.
type PendingError struct{ Approval Approval }

func (e *PendingError) Error() string {
	return fmt.Sprintf("flow: approval %s pending for %s on %s", e.Approval.ID, e.Approval.Binding.Operation, e.Approval.Binding.Target)
}

// ParamsDigest is the canonical SHA-256 of an effect's parameters: JSON with
// object keys sorted and numbers kept in their exact textual form, so the same
// parameters always produce the same digest on every runtime and any change
// produces a different one.
func ParamsDigest(params any) (string, error) {
	raw, err := json.Marshal(params)
	if err != nil {
		return "", fmt.Errorf("%w: params are not JSON: %v", ErrApprovalInvalid, err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return "", fmt.Errorf("%w: params are not JSON: %v", ErrApprovalInvalid, err)
	}
	canon, err := json.Marshal(v) // encoding/json emits map keys sorted
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrApprovalInvalid, err)
	}
	sum := sha256.Sum256(canon)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// approvalID is derived from the key and every binding field except the expiry
// (which is assigned when the approval is first requested). Length-prefixing
// keeps field boundaries unambiguous.
func approvalID(key string, b Binding) string {
	h := sha256.New()
	for _, f := range []string{key, b.Operation, b.Tenant, b.Actor, string(b.ActorKind), b.Target, b.ParamsDigest, b.PolicyVersion} {
		fmt.Fprintf(h, "%d:%s;", len(f), f)
	}
	return "apr_" + hex.EncodeToString(h.Sum(nil))[:32]
}

// ledgerRecord is one line of the journal.
type ledgerRecord struct {
	Op       string     `json:"op"` // request | decision | consume
	ID       string     `json:"id"`
	Key      string     `json:"key,omitempty"`
	Binding  *Binding   `json:"binding,omitempty"`
	Approver *Principal `json:"approver,omitempty"`
	Approved bool       `json:"approved,omitempty"`
	Reason   string     `json:"reason,omitempty"`
	At       time.Time  `json:"at"`
}

// Gate decides whether an external effect may run, and journals every request,
// decision and consumption to its ledger. One process owns a ledger file.
type Gate struct {
	mu            sync.Mutex
	f             *os.File
	approvals     map[string]*Approval
	policyVersion string
	ttl           time.Duration
	now           func() time.Time
}

// GateOption configures a Gate.
type GateOption func(*Gate)

// WithClock replaces the gate's clock (tests, deterministic replays).
func WithClock(now func() time.Time) GateOption { return func(g *Gate) { g.now = now } }

// OpenGate opens (creating if needed) the ledger at path and replays it. The
// policyVersion is the version in force now; ttl is how long a requested
// approval stays decidable and an approved one stays usable. A torn final line
// — a crash mid-append — is cut off; any other bad record fails the open.
func OpenGate(path, policyVersion string, ttl time.Duration, opts ...GateOption) (*Gate, error) {
	if policyVersion == "" || ttl <= 0 {
		return nil, fmt.Errorf("%w: gate needs a policy version and a positive ttl", ErrApprovalInvalid)
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("flow: open approval ledger: %w", err)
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
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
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
		return fmt.Errorf("flow: scan approval ledger: %w", err)
	}
	if _, err := g.f.Seek(0, io.SeekEnd); err != nil {
		return fmt.Errorf("flow: seek approval ledger: %w", err)
	}
	return nil
}

// apply folds one record into memory. It is the single transition function,
// used both on replay and after a live append, so the journal and the running
// gate cannot disagree.
func (g *Gate) apply(r ledgerRecord) error {
	a := g.approvals[r.ID]
	switch r.Op {
	case "request":
		if r.Binding == nil || approvalID(r.Key, *r.Binding) != r.ID {
			return errors.New("request record does not match its id")
		}
		if a != nil && (a.State == StateDenied || a.State == StateConsumed) {
			return fmt.Errorf("re-request of %s approval %s", a.State, r.ID)
		}
		g.approvals[r.ID] = &Approval{ID: r.ID, Key: r.Key, Binding: *r.Binding, State: StatePending}
	case "decision":
		if a == nil || a.State != StatePending || r.Approver == nil {
			return fmt.Errorf("decision on non-pending approval %s", r.ID)
		}
		if err := mayDecide(a.Binding, *r.Approver); err != nil {
			return err
		}
		a.State, a.Approver, a.Reason, a.DecidedAt = StateDenied, r.Approver, r.Reason, r.At
		if r.Approved {
			a.State = StateApproved
		}
	case "consume":
		if a == nil || a.State != StateApproved {
			return fmt.Errorf("consume of non-approved approval %s", r.ID)
		}
		a.State = StateConsumed
	default:
		return fmt.Errorf("unknown op %q", r.Op)
	}
	return nil
}

// append writes one record, fsyncs it, then applies it. A record is only in
// effect once it is on disk.
func (g *Gate) append(r ledgerRecord) error {
	line, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if _, err := g.f.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("flow: append approval ledger: %w", err)
	}
	if err := g.f.Sync(); err != nil {
		return fmt.Errorf("flow: sync approval ledger: %w", err)
	}
	return g.apply(r)
}

// mayDecide is the separation-of-duties rule: a decision comes from a human in
// the same tenant who is not the actor that would perform the effect.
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

// Close closes the ledger.
func (g *Gate) Close() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.f.Close()
}

// Authorize lets the described effect run now, or says why not. It returns nil
// only after the approval is durably consumed — call the effect right after,
// exactly once. Otherwise it returns a *PendingError (a human must decide; the
// request is journaled), ErrApprovalDenied, ErrAlreadyExecuted, or a validation
// error. An approval that lapsed undecided or unused is re-requested: a fresh
// human decision is needed.
func (g *Gate) Authorize(req EffectRequest) error {
	if req.Key == "" || req.Operation == "" || req.Target == "" {
		return fmt.Errorf("%w: effect needs key, operation and target", ErrApprovalInvalid)
	}
	if err := req.Actor.validate(); err != nil {
		return err
	}
	digest, err := ParamsDigest(req.Params)
	if err != nil {
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	b := Binding{
		Operation: req.Operation, Tenant: req.Actor.Tenant, Actor: req.Actor.ID, ActorKind: req.Actor.Kind,
		Target: req.Target, ParamsDigest: digest, PolicyVersion: g.policyVersion,
	}
	id := approvalID(req.Key, b)
	now := g.now().UTC()
	a := g.approvals[id]
	if a != nil {
		switch a.State {
		case StateDenied:
			return fmt.Errorf("%w: %s by %s: %s", ErrApprovalDenied, id, a.Approver.ID, a.Reason)
		case StateConsumed:
			return fmt.Errorf("%w: %s", ErrAlreadyExecuted, id)
		case StateApproved:
			if now.Before(a.Binding.ExpiresAt) {
				return g.append(ledgerRecord{Op: "consume", ID: id, At: now})
			}
		case StatePending:
			if now.Before(a.Binding.ExpiresAt) {
				return &PendingError{Approval: *a}
			}
		}
	}
	b.ExpiresAt = now.Add(g.ttl)
	if err := g.append(ledgerRecord{Op: "request", ID: id, Key: req.Key, Binding: &b, At: now}); err != nil {
		return err
	}
	return &PendingError{Approval: *g.approvals[id]}
}

// Approve records a human's approval. Approve and Deny refuse a model, the
// actor itself, another tenant, a lapsed approval, or one bound to a policy
// version that is no longer in force.
func (g *Gate) Approve(id string, approver Principal, reason string) error {
	return g.decide(id, approver, true, reason)
}

// Deny records a human's denial; the effect will never run under this binding.
func (g *Gate) Deny(id string, approver Principal, reason string) error {
	return g.decide(id, approver, false, reason)
}

func (g *Gate) decide(id string, approver Principal, approved bool, reason string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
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
	return g.append(ledgerRecord{Op: "decision", ID: id, Approver: &ap, Approved: approved, Reason: reason, At: now})
}

// Get returns one approval.
func (g *Gate) Get(id string) (Approval, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	a, ok := g.approvals[id]
	if !ok {
		return Approval{}, false
	}
	return *a, true
}

// Pending lists the approvals a human can decide now in one tenant: pending,
// unexpired and bound to the policy in force. Sorted by expiry, soonest first.
// This is what a restarted runner shows to recover interrupted work.
func (g *Gate) Pending(tenant string) []Approval {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	var out []Approval
	for _, a := range g.approvals {
		if a.State == StatePending && a.Binding.Tenant == tenant &&
			a.Binding.PolicyVersion == g.policyVersion && now.Before(a.Binding.ExpiresAt) {
			out = append(out, *a)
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
