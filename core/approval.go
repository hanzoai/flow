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
// The effect is identified by (tenant, idempotency key). The first request
// under that identity fixes its binding — operation, actor, target and the
// exact canonical parameters — and the policy version and expiry it is decided
// under. A later request under the same identity with a different actor,
// operation, target or parameters fails (ErrBindingMismatch): one key, one
// effect. The effect executes at most once per identity, ever, across retries,
// duplicate triggers, restarts and policy changes; what executes is exactly the
// canonical parameters the human saw. Its receipt is journaled, so a re-run
// gets the recorded result instead of executing again and the graph resumes.
//
// Only a human principal decides, never the actor that would perform the
// effect, and only within the actor's tenant: a model can neither approve nor
// deny any approval, its own or another's. A decision names the exact binding
// the human was shown (Approve takes the Approval from Pending), so it cannot
// land on a binding that was re-requested under another policy or expiry.
//
// The ledger is an append-only, fsynced JSON-lines journal on a local
// filesystem, exclusively locked by the one Gate that owns it on one host, and
// replayed on open — so pending, approved and executed state survives crash
// and restart with no hosted scheduler. Every record is re-checked against the
// transition rules on replay, so a record that breaks a rule (a model's
// decision, a decision after expiry, a second execution) fails the open. The
// ledger is not signed: whoever can write the file (mode 0600, the runner's
// own account) is trusted.
//
// The gate governs Effect nodes run by the Scheduler. In-process code can
// always perform side effects some other way; components with side effects
// must be declared as Effects to be governed.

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
	maxIdentLen = 256     // principal ID, tenant
	maxFieldLen = 1024    // key, operation, target, reason
	maxJSONLen  = 1 << 20 // canonical params, receipt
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

func (b Binding) equal(o Binding) bool {
	return b.sameEffect(o) && b.PolicyVersion == o.PolicyVersion && b.ExpiresAt.Equal(o.ExpiresAt)
}

// ApprovalState is the lifecycle of one approval:
//
//	pending -> approved -> executing -> done | failed
//	pending -> denied
//
// pending and approved return to pending (a fresh decision) when the approval
// lapses or the policy version changes. denied, done and failed are terminal;
// executing stays until the effect reports its outcome.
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
	Receipt   string        `json:"receipt,omitempty"`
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
	// Key is the idempotency key of this effect within the actor's tenant: the
	// same trigger retried, or delivered twice, carries the same key and so
	// resolves to the same approval.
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
// parameters a human approved, decoded from the digested canonical bytes
// (numbers are json.Number). Only a Gate issues a valid one.
type ApprovedEffect struct {
	gate                  *Gate
	release               uint64 // which release of the approval this handle is
	id, operation, target string
	params                any
	approver              Principal
}

func (a ApprovedEffect) ApprovalID() string  { return a.id }
func (a ApprovedEffect) Operation() string   { return a.operation }
func (a ApprovedEffect) Target() string      { return a.target }
func (a ApprovedEffect) Params() any         { return a.params }
func (a ApprovedEffect) Approver() Principal { return a.approver }

// Valid reports whether a Gate issued this ApprovedEffect.
func (a ApprovedEffect) Valid() bool { return a.gate != nil }

var (
	ErrApprovalInvalid   = errors.New("flow: invalid approval")
	ErrApprovalUnknown   = errors.New("flow: unknown approval")
	ErrApprovalForbidden = errors.New("flow: approval forbidden")
	ErrApprovalDenied    = errors.New("flow: approval denied")
	ErrApprovalExpired   = errors.New("flow: approval expired")
	ErrApprovalDecided   = errors.New("flow: approval already decided")
	ErrPolicyChanged     = errors.New("flow: approval policy version is not current")
	// ErrApprovalStale: the decision names a binding that is no longer the one
	// pending (it was re-requested). Show the human the current one.
	ErrApprovalStale = errors.New("flow: approval changed since it was shown")
	// ErrBindingMismatch: the key was already used for a different effect.
	ErrBindingMismatch = errors.New("flow: idempotency key reused for a different effect")
	// ErrAlreadyExecuted: the effect ran and succeeded; it never runs again.
	// The error is an *ExecutedError carrying the recorded receipt.
	ErrAlreadyExecuted = errors.New("flow: effect already executed")
	// ErrEffectFailed: the effect ran and reported failure. Reconcile with the
	// target, then retry under a new key if it should happen.
	ErrEffectFailed = errors.New("flow: effect failed")
	// ErrNotPerformed: returned (wrapped) by Effect.Execute when it is certain
	// the effect did not happen (refused before anything was sent). The
	// approval stays approved and the effect may be attempted again.
	ErrNotPerformed = errors.New("flow: effect not performed")
	// ErrInFlight: the effect is executing right now in this process.
	ErrInFlight = errors.New("flow: effect in flight")
	// ErrOutcomeUnknown: the effect was started but no outcome was recorded
	// before the process stopped. It may or may not have happened: reconcile
	// with the target and record what happened with Resolve. The gate will not
	// start it again. Effect.Execute returns it (wrapped) when it cannot tell
	// whether the effect happened; a cancelled context counts as unknown too.
	ErrOutcomeUnknown    = errors.New("flow: effect outcome unknown")
	ErrLedgerCorrupt     = errors.New("flow: approval ledger corrupt")
	ErrLedgerLocked      = errors.New("flow: approval ledger is open in another process")
	ErrLedgerUnsupported = errors.New("flow: approval ledger needs an exclusive file lock this platform does not provide")
	// ErrGateBroken: a ledger write or sync failed; the gate refuses all work
	// until reopened, so memory never runs ahead of disk.
	ErrGateBroken = errors.New("flow: approval gate unusable after ledger write failure")
	ErrGateClosed = errors.New("flow: approval gate closed")
)

// PendingError is returned by Authorize when the effect is waiting for a human.
// A run that gets it stops before the effect; re-running with the same key
// after the decision continues from there.
type PendingError struct{ Approval Approval }

func (e *PendingError) Error() string {
	return fmt.Sprintf("flow: approval %s pending for %s on %s", e.Approval.ID, e.Approval.Binding.Operation, e.Approval.Binding.Target)
}

// ExecutedError is returned by Authorize for an effect that already succeeded.
// Receipt is its recorded result, decoded (numbers are json.Number).
type ExecutedError struct {
	ID      string
	Receipt any
}

func (e *ExecutedError) Error() string { return fmt.Sprintf("%v: %s", ErrAlreadyExecuted, e.ID) }
func (e *ExecutedError) Unwrap() error { return ErrAlreadyExecuted }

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

// canonicalJSON encodes plain JSON values canonically: object keys sorted by
// byte order, no insignificant whitespace, no HTML escaping, numbers as
// encoding/json formats the Go value (json.Number verbatim), and U+2028/U+2029
// escaped as  / . Another runtime must produce the same bytes to get
// the same digest; the digest binds bytes, not numeric meaning (1 ≠ 1.0).
func canonicalJSON(v any) ([]byte, error) {
	if err := checkJSON(v, 0); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrApprovalInvalid, err)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrApprovalInvalid, err)
	}
	out := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	if len(out) > maxJSONLen {
		return nil, fmt.Errorf("%w: JSON exceeds %d bytes", ErrApprovalInvalid, maxJSONLen)
	}
	return out, nil
}

func digestOf(canon []byte) string {
	sum := sha256.Sum256(canon)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// CanonicalParams returns the canonical JSON of params and its SHA-256 digest.
func CanonicalParams(params any) (canon []byte, digest string, err error) {
	canon, err = canonicalJSON(params)
	if err != nil {
		return nil, "", err
	}
	return canon, digestOf(canon), nil
}

// decodeCanonical decodes s, rejecting anything — trailing data included —
// that is not exactly the canonical encoding of the value it decodes to.
func decodeCanonical(s string) (any, error) {
	dec := json.NewDecoder(bytes.NewReader([]byte(s)))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	canon, err := canonicalJSON(v)
	if err != nil {
		return nil, err
	}
	if string(canon) != s {
		return nil, errors.New("JSON is not canonical")
	}
	return v, nil
}

// approvalID is the full SHA-256 of the effect's identity: tenant and key,
// length-prefixed so field boundaries are unambiguous.
func approvalID(tenant, key string) string {
	h := sha256.New()
	for _, f := range []string{tenant, key} {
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
	Retry    bool       `json:"retry,omitempty"` // outcome: certainly not performed
	Receipt  string     `json:"receipt,omitempty"`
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
	inFlight      map[string]uint64 // executing in this process: id -> release
	releases      uint64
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
	if err := validField("policy version", policyVersion); err != nil || ttl < time.Second || ttl%time.Second != 0 {
		return nil, fmt.Errorf("%w: gate needs a policy version and a ttl of whole seconds", ErrApprovalInvalid)
	}
	f, err := openLedger(path)
	if err != nil {
		return nil, err
	}
	g := &Gate{f: f, approvals: map[string]*Approval{}, inFlight: map[string]uint64{},
		policyVersion: policyVersion, ttl: ttl, now: time.Now}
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
	sc.Buffer(make([]byte, 64*1024), 8*maxJSONLen)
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
		if b == nil || approvalID(b.Tenant, r.Key) != r.ID {
			return errors.New("request record does not match its id")
		}
		if _, err := decodeCanonical(r.Params); err != nil || digestOf([]byte(r.Params)) != b.ParamsDigest {
			return errors.New("request params are not the canonical bytes of their digest")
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
		if a == nil || a.State != StatePending || r.Approver == nil || r.Binding == nil {
			return errors.New("decision on non-pending approval")
		}
		if !r.Binding.equal(a.Binding) {
			return errors.New("decision names a binding that is not the pending one")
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
		if r.Retry {
			if r.OK {
				return errors.New("outcome both done and not performed")
			}
			a.State = StateApproved
			break
		}
		if r.OK {
			if _, err := decodeCanonical(r.Receipt); err != nil {
				return fmt.Errorf("receipt: %v", err)
			}
			a.State, a.Receipt = StateDone, r.Receipt
		} else {
			a.State, a.Outcome = StateFailed, r.Reason
		}
	default:
		return fmt.Errorf("unknown op %q", r.Op)
	}
	return nil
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
	if err := g.apply(r); err != nil {
		g.broken = err // disk holds a record memory refused: stop, reopen fails closed
		return fmt.Errorf("%w: %v", ErrGateBroken, err)
	}
	return nil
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

// clock is the gate's time, in UTC, truncated to whole seconds: every time the
// gate records (expiry, use-by, decision) survives a round trip through a
// client whose time type keeps only milliseconds, so a UI that echoes an
// Approval back is never refused as stale. Expiry follows the wall clock.
func (g *Gate) clock() time.Time { return g.now().UTC().Truncate(time.Second) }

func (g *Gate) usable() error {
	if errors.Is(g.broken, ErrGateClosed) {
		return ErrGateClosed
	}
	if g.broken != nil {
		return fmt.Errorf("%w: %v", ErrGateBroken, g.broken)
	}
	return nil
}

// Close unlocks and closes the ledger.
func (g *Gate) Close() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if errors.Is(g.broken, ErrGateClosed) {
		return nil
	}
	g.broken = ErrGateClosed
	return g.f.Close()
}

// Authorize lets the described effect run now, or says why not. On success
// the effect is journaled as executing and the caller MUST run exactly the
// returned ApprovedEffect, then report with Complete. Otherwise it returns a
// *PendingError (a human must decide; the request is journaled), an
// *ExecutedError with the recorded receipt, ErrApprovalDenied,
// ErrBindingMismatch, ErrEffectFailed, ErrInFlight, ErrOutcomeUnknown or a
// validation error. An approval that lapsed, or was made under a policy
// version no longer in force, goes back to pending for a fresh human decision
// on the same effect.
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
	id := approvalID(b.Tenant, req.Key)
	now := g.clock()
	if a := g.approvals[id]; a != nil {
		if a.Key != req.Key || !a.Binding.sameEffect(b) {
			return ApprovedEffect{}, fmt.Errorf("%w: %s", ErrBindingMismatch, id)
		}
		current := a.Binding.PolicyVersion == g.policyVersion
		switch a.State {
		case StateDenied:
			return ApprovedEffect{}, fmt.Errorf("%w: %s by %s: %s", ErrApprovalDenied, id, a.Approver.ID, a.Reason)
		case StateDone:
			receipt, err := decodeCanonical(a.Receipt)
			if err != nil {
				return ApprovedEffect{}, err
			}
			return ApprovedEffect{}, &ExecutedError{ID: id, Receipt: receipt}
		case StateFailed:
			return ApprovedEffect{}, fmt.Errorf("%w: %s: %s", ErrEffectFailed, id, a.Outcome)
		case StateExecuting:
			if _, ok := g.inFlight[id]; ok {
				return ApprovedEffect{}, fmt.Errorf("%w: %s", ErrInFlight, id)
			}
			return ApprovedEffect{}, fmt.Errorf("%w: %s", ErrOutcomeUnknown, id)
		case StateApproved:
			if current && now.Before(a.UseBy) {
				params, err := decodeCanonical(a.Params)
				if err != nil {
					return ApprovedEffect{}, err
				}
				if err := g.append(ledgerRecord{Op: "execute", ID: id, At: now}); err != nil {
					return ApprovedEffect{}, err
				}
				g.releases++
				g.inFlight[id] = g.releases
				return ApprovedEffect{gate: g, release: g.releases, id: id, operation: a.Binding.Operation, target: a.Binding.Target,
					params: params, approver: *a.Approver}, nil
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

// Complete records the outcome of an effect this gate released. Each handle is
// single use: only the handle of the current release is accepted.
//
//   - effectErr == nil: it succeeded with receipt — its result as plain JSON
//     values, which later re-runs receive instead of executing again;
//   - wraps ErrOutcomeUnknown, context.Canceled or context.DeadlineExceeded
//     (even alongside ErrNotPerformed): it may or may not have happened;
//     nothing is recorded and it waits for a human to reconcile and Resolve it;
//   - wraps only ErrNotPerformed (every joined leg says not performed): it
//     certainly did not happen; it stays approved and may be attempted again;
//   - any other error: it failed; the message is kept and it never runs again.
func (g *Gate) Complete(ae ApprovedEffect, receipt any, effectErr error) error {
	if ae.gate != g {
		return fmt.Errorf("%w: effect was not released by this gate", ErrApprovalInvalid)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if rel, ok := g.inFlight[ae.id]; !ok || rel != ae.release {
		return fmt.Errorf("%w: %s is not in flight under this release", ErrApprovalInvalid, ae.id)
	}
	switch {
	case errors.Is(effectErr, ErrOutcomeUnknown), errors.Is(effectErr, context.Canceled), errors.Is(effectErr, context.DeadlineExceeded):
		// Anything suggesting the effect may have happened wins over
		// ErrNotPerformed, so a joined "leg 1 not sent, leg 2 unknown" is unknown.
		delete(g.inFlight, ae.id)
		return nil
	case errors.Is(effectErr, ErrNotPerformed) && onlyNotPerformed(effectErr):
		if err := g.usable(); err != nil {
			return err
		}
		if err := g.append(ledgerRecord{Op: "outcome", ID: ae.id, Retry: true, At: g.clock()}); err != nil {
			return err
		}
		delete(g.inFlight, ae.id)
		return nil
	}
	return g.record(ae.id, receipt, effectErr)
}

// onlyNotPerformed reports whether every leaf of err's tree says "not
// performed": a joined error with any other failure (an HTTP 500 after a debit)
// is a failure, not a safe retry.
func onlyNotPerformed(err error) bool {
	if err == nil {
		return false
	}
	if err == ErrNotPerformed {
		return true
	}
	switch u := err.(type) {
	case interface{ Unwrap() []error }:
		for _, e := range u.Unwrap() {
			if !onlyNotPerformed(e) {
				return false
			}
		}
		return true
	case interface{ Unwrap() error }:
		return onlyNotPerformed(u.Unwrap())
	}
	return false
}

// abandon releases an in-flight effect without an outcome (its executor
// panicked): it becomes of unknown outcome, for a human to reconcile and
// Resolve, instead of staying in flight until the process restarts.
func (g *Gate) abandon(ae ApprovedEffect) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if rel, ok := g.inFlight[ae.id]; ok && rel == ae.release {
		delete(g.inFlight, ae.id)
	}
}

func (g *Gate) isInFlight(id string) bool {
	_, ok := g.inFlight[id]
	return ok
}

// Resolve records, after reconciling with the target, what happened to an
// effect whose outcome is unknown (ErrOutcomeUnknown). Only a human in the
// actor's tenant, who is not the actor, may resolve.
func (g *Gate) Resolve(tenant, id string, by Principal, receipt any, effectErr error) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	a := g.approvals[id]
	if a == nil || a.Binding.Tenant != tenant {
		return fmt.Errorf("%w: %s", ErrApprovalUnknown, id)
	}
	if err := mayDecide(a.Binding, by); err != nil {
		return err
	}
	if _, ok := g.inFlight[id]; a.State != StateExecuting || ok {
		return fmt.Errorf("%w: %s is %s, not of unknown outcome", ErrApprovalInvalid, id, a.State)
	}
	return g.record(id, receipt, effectErr)
}

func (g *Gate) record(id string, receipt any, effectErr error) error {
	if err := g.usable(); err != nil {
		return err
	}
	r := ledgerRecord{Op: "outcome", ID: id, OK: effectErr == nil, At: g.clock()}
	var badReceipt error
	if effectErr == nil {
		canon, err := canonicalJSON(receipt)
		if err != nil {
			// The effect happened but its result cannot be journaled: record
			// it as failed so it is never run again, and say why.
			badReceipt = fmt.Errorf("effect succeeded with an unrecordable receipt, reconcile with the target: %w", err)
			effectErr = badReceipt
			r.OK = false
		} else {
			r.Receipt = string(canon)
		}
	}
	if effectErr != nil {
		r.Reason = truncate(effectErr.Error(), maxFieldLen)
	}
	if err := g.append(r); err != nil {
		return err
	}
	delete(g.inFlight, id)
	return badReceipt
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

// Approve records a human's approval of exactly the approval they were shown
// (as returned by Pending or a PendingError). Approve and Deny refuse a model,
// a service, the actor itself, another tenant, a binding that changed since it
// was shown, a lapsed approval, or one bound to a policy version that is no
// longer in force.
func (g *Gate) Approve(shown Approval, approver Principal, reason string) error {
	return g.decide(shown, approver, true, reason)
}

// Deny records a human's denial; the effect will never run under this key.
func (g *Gate) Deny(shown Approval, approver Principal, reason string) error {
	return g.decide(shown, approver, false, reason)
}

func (g *Gate) decide(shown Approval, approver Principal, approved bool, reason string) error {
	if len(reason) > maxFieldLen || !utf8.ValidString(reason) {
		return fmt.Errorf("%w: reason must be at most %d bytes of UTF-8", ErrApprovalInvalid, maxFieldLen)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := g.usable(); err != nil {
		return err
	}
	a := g.approvals[shown.ID]
	if a == nil || a.Binding.Tenant != approver.Tenant {
		return fmt.Errorf("%w: %s", ErrApprovalUnknown, shown.ID)
	}
	if err := mayDecide(a.Binding, approver); err != nil {
		return err
	}
	if a.State != StatePending {
		return fmt.Errorf("%w: %s is %s", ErrApprovalDecided, a.ID, a.State)
	}
	if a.Binding.PolicyVersion != g.policyVersion {
		return fmt.Errorf("%w: bound to %s, in force %s", ErrPolicyChanged, a.Binding.PolicyVersion, g.policyVersion)
	}
	if !shown.Binding.equal(a.Binding) || shown.Params != a.Params {
		return fmt.Errorf("%w: %s", ErrApprovalStale, a.ID)
	}
	now := g.clock()
	if !now.Before(a.Binding.ExpiresAt) {
		return fmt.Errorf("%w: %s at %s", ErrApprovalExpired, a.ID, a.Binding.ExpiresAt.Format(time.RFC3339))
	}
	ap, b := approver, a.Binding
	r := ledgerRecord{Op: "decision", ID: a.ID, Binding: &b, Approver: &ap, Approved: approved, Reason: reason, At: now}
	if approved {
		r.UseBy = now.Add(g.ttl)
	}
	return g.append(r)
}

// Get returns a copy of one approval in tenant.
func (g *Gate) Get(tenant, id string) (Approval, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	a, ok := g.approvals[id]
	if !ok || a.Binding.Tenant != tenant {
		return Approval{}, false
	}
	return a.clone(), true
}

// List returns copies of the approvals in tenant that are in any of states,
// sorted by ID — e.g. StateExecuting after a restart lists the effects of
// unknown outcome that need reconciling and Resolve.
func (g *Gate) List(tenant string, states ...ApprovalState) []Approval {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []Approval
	for _, a := range g.approvals {
		if a.Binding.Tenant != tenant {
			continue
		}
		for _, st := range states {
			if a.State == st && !(st == StateExecuting && g.isInFlight(a.ID)) {
				out = append(out, a.clone())
				break
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Pending lists the approvals a human can decide now in one tenant: pending,
// unexpired and bound to the policy in force, soonest expiry first. This is
// what a restarted runner shows to recover interrupted work. Approvals that
// lapsed or predate the policy reappear when their trigger runs again.
func (g *Gate) Pending(tenant string) []Approval {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.clock()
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
// write to a third-party system). It has no Run: the Scheduler executes it
// only through its Gate, with the ApprovedEffect the gate issues after a human
// approval. Spec derives the operation, target and exact parameters from the
// node's inputs; Execute must act on the ApprovedEffect alone and return a
// receipt (plain JSON values) of what happened; Emit maps a receipt to the
// node's output ports. Emit is used both right after execution and when a
// re-run finds the effect already done, so downstream nodes always see the
// same outputs and a graph resumes past executed effects. Add it to a graph
// with AddEffect.
type Effect interface {
	ID() string
	Ins() []Port
	Outs() []Port
	Spec(in Inputs) (EffectSpec, error)
	Execute(ctx context.Context, approved ApprovedEffect) (receipt any, err error)
	Emit(receipt any) (Outputs, error)
}

// EffectSpec is what an Effect node is about to do.
type EffectSpec struct {
	Operation string
	Target    string
	Params    any
}
