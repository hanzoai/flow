package flow

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var (
	agent = Principal{ID: "agent:assistant", Tenant: "acme", Kind: KindModel}
	owner = Principal{ID: "user:james", Tenant: "acme", Kind: KindHuman}
)

// clock is a settable test clock.
type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newClock() *clock { return &clock{t: time.Date(2026, 3, 29, 0, 30, 0, 0, time.UTC)} }

func openTestGate(t *testing.T, path, policy string, c *clock) *Gate {
	t.Helper()
	g, err := OpenGate(path, policy, time.Hour, WithClock(c.now))
	if err != nil {
		t.Fatalf("OpenGate: %v", err)
	}
	t.Cleanup(func() { g.Close() })
	return g
}

func ledgerPath(t *testing.T) string { return filepath.Join(t.TempDir(), "approvals.jsonl") }

func payment(amount any) EffectRequest {
	return EffectRequest{
		Key: "run-1/pay", Operation: "payment.send", Target: "iban:IE00BANK1",
		Params: map[string]any{"amount": amount, "currency": "EUR"}, Actor: agent,
	}
}

func authErr(_ ApprovedEffect, err error) error { return err }

// pendingID asserts err is a *PendingError and returns its approval ID.
func pendingID(t *testing.T, err error) string {
	t.Helper()
	var pe *PendingError
	if !errors.As(err, &pe) {
		t.Fatalf("want *PendingError, got %v", err)
	}
	return pe.Approval.ID
}

// approve requests the payment, has the owner approve it, and returns its ID.
func approve(t *testing.T, g *Gate, req EffectRequest) string {
	t.Helper()
	id := pendingID(t, authErr(g.Authorize(req)))
	must(t, g.Approve(id, owner, "ok"))
	return id
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestApproval_BindsEveryField(t *testing.T) {
	c := newClock()
	g := openTestGate(t, ledgerPath(t), "policy-7", c)
	id := pendingID(t, authErr(g.Authorize(payment(100))))
	a, _ := g.Get(id)
	want := Binding{Operation: "payment.send", Tenant: "acme", Actor: "agent:assistant", ActorKind: KindModel,
		Target: "iban:IE00BANK1", PolicyVersion: "policy-7", ExpiresAt: c.t.Add(time.Hour)}
	_, want.ParamsDigest, _ = CanonicalParams(map[string]any{"currency": "EUR", "amount": 100})
	if a.Binding != want {
		t.Fatalf("binding\n got %+v\nwant %+v", a.Binding, want)
	}
	if a.Params != `{"amount":100,"currency":"EUR"}` {
		t.Fatalf("params shown to approver = %s", a.Params)
	}
}

func TestApproval_ModelCannotApproveItsOwnAction(t *testing.T) {
	g := openTestGate(t, ledgerPath(t), "p1", newClock())
	id := pendingID(t, authErr(g.Authorize(payment(100))))
	if err := g.Approve(id, agent, "looks fine"); !errors.Is(err, ErrApprovalForbidden) {
		t.Fatalf("model self-approval: want ErrApprovalForbidden, got %v", err)
	}
	other := Principal{ID: "agent:reviewer", Tenant: "acme", Kind: KindModel}
	if err := g.Approve(id, other, ""); !errors.Is(err, ErrApprovalForbidden) {
		t.Fatalf("other model: want ErrApprovalForbidden, got %v", err)
	}
	if err := g.Deny(id, other, ""); !errors.Is(err, ErrApprovalForbidden) {
		t.Fatalf("model deny: want ErrApprovalForbidden, got %v", err)
	}
	svc := Principal{ID: "svc:scheduler", Tenant: "acme", Kind: KindService}
	if err := g.Approve(id, svc, ""); !errors.Is(err, ErrApprovalForbidden) {
		t.Fatalf("service approve: want ErrApprovalForbidden, got %v", err)
	}
	pendingID(t, authErr(g.Authorize(payment(100))))
}

func TestApproval_ActorCannotApproveOwnActionEvenAsHuman(t *testing.T) {
	g := openTestGate(t, ledgerPath(t), "p1", newClock())
	req := payment(100)
	req.Actor = owner
	id := pendingID(t, authErr(g.Authorize(req)))
	if err := g.Approve(id, owner, ""); !errors.Is(err, ErrApprovalForbidden) {
		t.Fatalf("human self-approval: want ErrApprovalForbidden, got %v", err)
	}
}

func TestApproval_NonCanonicalIdentityRefused(t *testing.T) {
	g := openTestGate(t, ledgerPath(t), "p1", newClock())
	req := payment(100)
	req.Actor = Principal{ID: "user:james", Tenant: "acme", Kind: KindHuman}
	id := pendingID(t, authErr(g.Authorize(req)))
	// Aliases of the actor must not count as a different approver.
	for _, alias := range []string{"user:James", "user:james ", "user:ja​mes", ""} {
		p := Principal{ID: alias, Tenant: "acme", Kind: KindHuman}
		if err := g.Approve(id, p, ""); !errors.Is(err, ErrApprovalInvalid) {
			t.Fatalf("alias %q: want ErrApprovalInvalid, got %v", alias, err)
		}
	}
	bad := payment(100)
	bad.Actor.ID = "Agent:Assistant"
	if err := authErr(g.Authorize(bad)); !errors.Is(err, ErrApprovalInvalid) {
		t.Fatalf("non-canonical actor: want ErrApprovalInvalid, got %v", err)
	}
}

func TestApproval_OtherTenantCannotApprove(t *testing.T) {
	g := openTestGate(t, ledgerPath(t), "p1", newClock())
	id := pendingID(t, authErr(g.Authorize(payment(100))))
	mallory := Principal{ID: "user:mallory", Tenant: "globex", Kind: KindHuman}
	if err := g.Approve(id, mallory, ""); !errors.Is(err, ErrApprovalForbidden) {
		t.Fatalf("cross-tenant: want ErrApprovalForbidden, got %v", err)
	}
	if got := g.Pending("globex"); len(got) != 0 {
		t.Fatalf("other tenant sees %d pending approvals", len(got))
	}
}

func TestApproval_ExecutesApprovedParamsExactlyOnce(t *testing.T) {
	g := openTestGate(t, ledgerPath(t), "p1", newClock())
	id := approve(t, g, payment(100))
	ae, err := g.Authorize(payment(100))
	must(t, err)
	if ae.ApprovalID() != id || ae.Operation() != "payment.send" || ae.Target() != "iban:IE00BANK1" || ae.Approver() != owner {
		t.Fatalf("approved effect = %+v", ae)
	}
	if p := ae.Params().(map[string]any); p["amount"] != json.Number("100") || p["currency"] != "EUR" {
		t.Fatalf("params = %#v", p)
	}
	if _, err := g.Authorize(payment(100)); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("while executing: want ErrOutcomeUnknown, got %v", err)
	}
	must(t, g.Complete(id, nil))
	if _, err := g.Authorize(payment(100)); !errors.Is(err, ErrAlreadyExecuted) {
		t.Fatalf("after done: want ErrAlreadyExecuted, got %v", err)
	}
	if err := g.Approve(id, owner, "again"); !errors.Is(err, ErrApprovalDecided) {
		t.Fatalf("re-approve: want ErrApprovalDecided, got %v", err)
	}
}

// Review finding 1: one key, one effect — drifted params, operation or target
// under a used key never earn a second approval.
func TestApproval_KeyReuseForDifferentEffectFails(t *testing.T) {
	g := openTestGate(t, ledgerPath(t), "p1", newClock())
	id := approve(t, g, payment(100))
	_, err := g.Authorize(payment(100))
	must(t, err)
	must(t, g.Complete(id, nil))
	for name, req := range map[string]EffectRequest{
		"params":    payment(10000),
		"float":     payment(100.5),
		"target":    func() EffectRequest { r := payment(100); r.Target = "iban:xx99evil"; return r }(),
		"operation": func() EffectRequest { r := payment(100); r.Operation = "payment.refund"; return r }(),
	} {
		if _, err := g.Authorize(req); !errors.Is(err, ErrBindingMismatch) {
			t.Fatalf("%s drift: want ErrBindingMismatch, got %v", name, err)
		}
	}
	// Drift while still pending is refused too, and the pending one is untouched.
	req := payment(1)
	req.Key = "run-2/pay"
	id2 := pendingID(t, authErr(g.Authorize(req)))
	req.Params = map[string]any{"amount": 2, "currency": "EUR"}
	if _, err := g.Authorize(req); !errors.Is(err, ErrBindingMismatch) {
		t.Fatalf("pending drift: want ErrBindingMismatch, got %v", err)
	}
	if a, _ := g.Get(id2); a.State != StatePending || a.Params != `{"amount":1,"currency":"EUR"}` {
		t.Fatalf("pending approval changed: %+v", a)
	}
}

// Review finding 1: a policy bump after execution does not reopen the key.
func TestApproval_PolicyBumpNeverRepeatsExecutedEffect(t *testing.T) {
	path, c := ledgerPath(t), newClock()
	g := openTestGate(t, path, "p1", c)
	id := approve(t, g, payment(100))
	_, err := g.Authorize(payment(100))
	must(t, err)
	must(t, g.Complete(id, nil))
	g.Close()
	g = openTestGate(t, path, "p2", c)
	if _, err := g.Authorize(payment(100)); !errors.Is(err, ErrAlreadyExecuted) {
		t.Fatalf("after policy bump: want ErrAlreadyExecuted, got %v", err)
	}
}

func TestApproval_PolicyChangeNeedsFreshDecision(t *testing.T) {
	path, c := ledgerPath(t), newClock()
	g := openTestGate(t, path, "p1", c)
	pend := pendingID(t, authErr(g.Authorize(payment(100))))
	req := payment(5)
	req.Key = "run-1/other"
	appr := approve(t, g, req)
	g.Close()

	g = openTestGate(t, path, "p2", c)
	if err := g.Approve(pend, owner, ""); !errors.Is(err, ErrPolicyChanged) {
		t.Fatalf("approve under new policy: want ErrPolicyChanged, got %v", err)
	}
	if got := g.Pending("acme"); len(got) != 0 {
		t.Fatalf("stale-policy approvals listed as pending: %d", len(got))
	}
	// The old-policy grant does not authorize; the same approval returns to pending.
	if again := pendingID(t, authErr(g.Authorize(req))); again != appr {
		t.Fatalf("re-request id %s, want %s", again, appr)
	}
	if a, _ := g.Get(appr); a.Binding.PolicyVersion != "p2" || a.State != StatePending {
		t.Fatalf("after policy change: %+v", a)
	}
	must(t, g.Approve(appr, owner, "still fine"))
	_, err := g.Authorize(req)
	must(t, err)
}

func TestApproval_ExpiryRequiresFreshDecision(t *testing.T) {
	c := newClock()
	g := openTestGate(t, ledgerPath(t), "p1", c)
	id := pendingID(t, authErr(g.Authorize(payment(100))))
	c.t = c.t.Add(time.Hour)
	if err := g.Approve(id, owner, ""); !errors.Is(err, ErrApprovalExpired) {
		t.Fatalf("approve at expiry: want ErrApprovalExpired, got %v", err)
	}
	pendingID(t, authErr(g.Authorize(payment(100)))) // re-requested with a new expiry
	c.t = c.t.Add(59 * time.Minute)
	must(t, g.Approve(id, owner, "")) // the use window runs from the decision
	c.t = c.t.Add(59 * time.Minute)
	if a, _ := g.Get(id); a.State != StateApproved || !a.UseBy.Equal(c.t.Add(time.Minute)) {
		t.Fatalf("approved state %+v", a)
	}
	c.t = c.t.Add(time.Minute)
	pendingID(t, authErr(g.Authorize(payment(100)))) // unused grant lapsed
	if a, _ := g.Get(id); a.State != StatePending {
		t.Fatalf("lapsed grant state %s, want pending", a.State)
	}
}

func TestApproval_DeniedNeverRuns(t *testing.T) {
	g := openTestGate(t, ledgerPath(t), "p1", newClock())
	id := pendingID(t, authErr(g.Authorize(payment(100))))
	must(t, g.Deny(id, owner, "not this supplier"))
	for i := 0; i < 2; i++ {
		if _, err := g.Authorize(payment(100)); !errors.Is(err, ErrApprovalDenied) {
			t.Fatalf("after deny: want ErrApprovalDenied, got %v", err)
		}
	}
}

func TestApproval_FailedEffectIsNotRetriedUnderSameKey(t *testing.T) {
	g := openTestGate(t, ledgerPath(t), "p1", newClock())
	id := approve(t, g, payment(100))
	_, err := g.Authorize(payment(100))
	must(t, err)
	must(t, g.Complete(id, errors.New("bank timeout")))
	if _, err := g.Authorize(payment(100)); !errors.Is(err, ErrEffectFailed) || !strings.Contains(err.Error(), "bank timeout") {
		t.Fatalf("after failure: want ErrEffectFailed, got %v", err)
	}
	if err := g.Complete(id, nil); !errors.Is(err, ErrApprovalInvalid) {
		t.Fatalf("second outcome: want ErrApprovalInvalid, got %v", err)
	}
}

func TestApproval_SurvivesRestart(t *testing.T) {
	path, c := ledgerPath(t), newClock()
	g := openTestGate(t, path, "p1", c)
	id := pendingID(t, authErr(g.Authorize(payment(100))))
	g.Close() // restart while pending

	g = openTestGate(t, path, "p1", c)
	if p := g.Pending("acme"); len(p) != 1 || p[0].ID != id {
		t.Fatalf("recovered pending = %+v, want %s", p, id)
	}
	must(t, g.Approve(id, owner, ""))
	g.Close() // restart between approval and execution

	g = openTestGate(t, path, "p1", c)
	_, err := g.Authorize(payment(100))
	must(t, err)
	g.Close() // crash mid-effect: no outcome recorded

	g = openTestGate(t, path, "p1", c)
	if _, err := g.Authorize(payment(100)); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("after crash mid-effect: want ErrOutcomeUnknown, got %v", err)
	}
	must(t, g.Complete(id, nil)) // reconciled: the payment did go through
	g.Close()

	g = openTestGate(t, path, "p1", c)
	if _, err := g.Authorize(payment(100)); !errors.Is(err, ErrAlreadyExecuted) {
		t.Fatalf("after restart: want ErrAlreadyExecuted, got %v", err)
	}
}

// Review finding 2: a second process cannot open the same ledger.
func TestApproval_LedgerHasOneOwner(t *testing.T) {
	path := ledgerPath(t)
	g := openTestGate(t, path, "p1", newClock())
	if _, err := OpenGate(path, "p1", time.Hour); !errors.Is(err, ErrLedgerLocked) {
		t.Fatalf("second open: want ErrLedgerLocked, got %v", err)
	}
	g.Close()
	g2, err := OpenGate(path, "p1", time.Hour)
	must(t, err)
	g2.Close()
}

func appendLine(t *testing.T, path, line string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	must(t, err)
	_, err = f.WriteString(line)
	must(t, err)
	must(t, f.Close())
}

func TestApproval_TornTailIsCutRuleBreakingRecordsFailClosed(t *testing.T) {
	path, c := ledgerPath(t), newClock()
	g := openTestGate(t, path, "p1", c)
	id := pendingID(t, authErr(g.Authorize(payment(100))))
	g.Close()

	appendLine(t, path, `{"op":"decision","id":"`+id) // crash mid-append
	g = openTestGate(t, path, "p1", c)
	if a, _ := g.Get(id); a.State != StatePending {
		t.Fatalf("after torn tail: state %s, want pending", a.State)
	}
	g.Close()

	for name, line := range map[string]string{
		"model decision":     `{"op":"decision","id":"` + id + `","approver":{"id":"agent:assistant","tenant":"acme","kind":"model"},"approved":true,"at":"2026-03-29T00:31:00Z"}`,
		"late decision":      `{"op":"decision","id":"` + id + `","approver":{"id":"user:anyone","tenant":"acme","kind":"human"},"approved":true,"at":"2099-01-01T00:00:00Z"}`,
		"execute unapproved": `{"op":"execute","id":"` + id + `","at":"2026-03-29T00:31:00Z"}`,
	} {
		orig, _ := os.ReadFile(path)
		appendLine(t, path, line+"\n")
		if _, err := OpenGate(path, "p1", time.Hour, WithClock(c.now)); !errors.Is(err, ErrLedgerCorrupt) {
			t.Fatalf("%s: want ErrLedgerCorrupt, got %v", name, err)
		}
		must(t, os.WriteFile(path, orig, 0o600))
	}
}

// failingFile fails the next Write after writing part of it, or the next Sync.
type failingFile struct {
	ledgerFile
	failWrite, failSync bool
}

func (f *failingFile) Write(p []byte) (int, error) {
	if f.failWrite {
		f.failWrite = false
		n, _ := f.ledgerFile.Write(p[:len(p)/2])
		return n, errors.New("no space left on device")
	}
	return f.ledgerFile.Write(p)
}

func (f *failingFile) Sync() error {
	if f.failSync {
		f.failSync = false
		return errors.New("input/output error")
	}
	return f.ledgerFile.Sync()
}

// Review finding 4: a failed write is cut and the gate stops; the ledger
// still opens with everything that was durable.
func TestApproval_WriteOrSyncFailureStopsGateKeepsLedger(t *testing.T) {
	for _, mode := range []string{"write", "sync"} {
		t.Run(mode, func(t *testing.T) {
			path, c := ledgerPath(t), newClock()
			g := openTestGate(t, path, "p1", c)
			id := pendingID(t, authErr(g.Authorize(payment(100))))
			ff := &failingFile{ledgerFile: g.f, failWrite: mode == "write", failSync: mode == "sync"}
			g.f = ff
			if err := g.Approve(id, owner, ""); !errors.Is(err, ErrGateBroken) {
				t.Fatalf("failed append: want ErrGateBroken, got %v", err)
			}
			if a, _ := g.Get(id); a.State != StatePending {
				t.Fatalf("memory ran ahead of disk: %s", a.State)
			}
			if _, err := g.Authorize(payment(100)); !errors.Is(err, ErrGateBroken) {
				t.Fatalf("after failure: want ErrGateBroken, got %v", err)
			}
			g.Close()
			g = openTestGate(t, path, "p1", c)
			a, _ := g.Get(id)
			// A failed write leaves nothing; a failed sync may still have landed.
			if (mode == "write" && a.State != StatePending) || (mode == "sync" && a.State != StateApproved && a.State != StatePending) {
				t.Fatalf("%s: reopened state %s", mode, a.State)
			}
		})
	}
}

// Review findings 3 and 7: params that would escape the digest, and oversized
// fields, are refused before anything is journaled.
func TestApproval_RejectsUnbindableInput(t *testing.T) {
	type hidden struct {
		Amount int
		iban   string
	}
	g := openTestGate(t, ledgerPath(t), "p1", newClock())
	for name, params := range map[string]any{
		"struct":       hidden{1, "iban:evil"},
		"invalid utf8": map[string]any{"memo": "\xff"},
		"func":         func() {},
	} {
		r := payment(1)
		r.Params = params
		if _, err := g.Authorize(r); !errors.Is(err, ErrApprovalInvalid) {
			t.Fatalf("%s: want ErrApprovalInvalid, got %v", name, err)
		}
	}
	r := payment(1)
	r.Target = strings.Repeat("x", maxFieldLen+1)
	if _, err := g.Authorize(r); !errors.Is(err, ErrApprovalInvalid) {
		t.Fatalf("huge target: want ErrApprovalInvalid, got %v", err)
	}
	r = payment(strings.Repeat("9", maxParamsLen))
	if _, err := g.Authorize(r); !errors.Is(err, ErrApprovalInvalid) {
		t.Fatalf("huge params: want ErrApprovalInvalid, got %v", err)
	}
}

func TestApproval_GetReturnsCopy(t *testing.T) {
	g := openTestGate(t, ledgerPath(t), "p1", newClock())
	id := approve(t, g, payment(100))
	a, _ := g.Get(id)
	a.Approver.ID = "agent:assistant"
	if b, _ := g.Get(id); b.Approver.ID != owner.ID {
		t.Fatal("Get leaked internal approver")
	}
}

func TestCanonicalParams(t *testing.T) {
	c1, a, _ := CanonicalParams(map[string]any{"b": 1, "a": []any{"x", 2.5}})
	_, b, _ := CanonicalParams(map[string]any{"a": []any{"x", 2.5}, "b": 1})
	if a != b || !strings.HasPrefix(a, "sha256:") || string(c1) != `{"a":["x",2.5],"b":1}` {
		t.Fatalf("canonical: %s %s %s", c1, a, b)
	}
	if _, c, _ := CanonicalParams(map[string]any{"a": []any{"x", 2.5}, "b": 2}); a == c {
		t.Fatal("different params, same digest")
	}
}

// --- scheduler integration ---

// sendPayment is an Effect: it pays exactly the approved params and counts how
// many times the external effect actually happened.
type sendPayment struct {
	id    string
	calls *int
	fail  error
}

func (s sendPayment) ID() string   { return s.id }
func (s sendPayment) Ins() []Port  { return []Port{{Name: "in", Type: "text"}} }
func (s sendPayment) Outs() []Port { return []Port{{Name: "receipt", Type: "text"}} }
func (s sendPayment) Spec(in Inputs) (EffectSpec, error) {
	return EffectSpec{Operation: "payment.send", Target: "iban:IE00BANK1",
		Params: map[string]any{"memo": string(in["in"].(text)), "amount": 42}}, nil
}
func (s sendPayment) Execute(_ context.Context, ae ApprovedEffect) (Outputs, error) {
	*s.calls++
	if s.fail != nil {
		return nil, s.fail
	}
	p := ae.Params().(map[string]any)
	return Outputs{"receipt": text("paid " + p["amount"].(json.Number).String() + " for " + p["memo"].(string))}, nil
}

func paymentGraph(t *testing.T, pay sendPayment) *Graph {
	t.Helper()
	g := NewGraph()
	must(t, g.Add(source{id: "a", v: "invoice 42"}))
	must(t, g.AddEffect(pay))
	must(t, g.Wire(PortRef{"a", "out"}, PortRef{pay.id, "in"}))
	return g
}

func TestScheduler_EffectWaitsForHumanThenRunsOnce(t *testing.T) {
	path, c := ledgerPath(t), newClock()
	calls := 0
	pay := sendPayment{id: "pay", calls: &calls}
	ctx := WithRunIdentity(context.Background(), RunIdentity{Key: "trigger-2026-03-29T01:00Z", Actor: agent})

	gate := openTestGate(t, path, "p1", c)
	_, err := New().WithGate(gate).Run(ctx, paymentGraph(t, pay), InProcess, nil)
	id := pendingID(t, err)
	if calls != 0 {
		t.Fatalf("effect ran %d times before approval", calls)
	}
	gate.Close() // the runner restarts while waiting for the human

	gate = openTestGate(t, path, "p1", c)
	must(t, gate.Approve(id, owner, "pay it"))
	out, err := New().WithGate(gate).Run(ctx, paymentGraph(t, pay), InProcess, nil)
	must(t, err)
	if got := out["pay.receipt"]; got != text("paid 42 for invoice 42") || calls != 1 {
		t.Fatalf("out=%v calls=%d", out, calls)
	}
	if a, _ := gate.Get(id); a.State != StateDone {
		t.Fatalf("state %s, want done", a.State)
	}
	if _, err := New().WithGate(gate).Run(ctx, paymentGraph(t, pay), InProcess, nil); !errors.Is(err, ErrAlreadyExecuted) || calls != 1 {
		t.Fatalf("duplicate trigger: err=%v calls=%d", err, calls)
	}
}

func TestScheduler_EffectFailureIsJournaled(t *testing.T) {
	calls := 0
	pay := sendPayment{id: "pay", calls: &calls, fail: errors.New("card declined")}
	gate := openTestGate(t, ledgerPath(t), "p1", newClock())
	ctx := WithRunIdentity(context.Background(), RunIdentity{Key: "k", Actor: agent})
	_, err := New().WithGate(gate).Run(ctx, paymentGraph(t, pay), InProcess, nil)
	must(t, gate.Approve(pendingID(t, err), owner, ""))
	if _, err := New().WithGate(gate).Run(ctx, paymentGraph(t, pay), InProcess, nil); err == nil || !strings.Contains(err.Error(), "card declined") {
		t.Fatalf("want card declined, got %v", err)
	}
	if _, err := New().WithGate(gate).Run(ctx, paymentGraph(t, pay), InProcess, nil); !errors.Is(err, ErrEffectFailed) || calls != 1 {
		t.Fatalf("retry after failure: err=%v calls=%d", err, calls)
	}
}

func TestScheduler_DeniedEffectFailsRun(t *testing.T) {
	calls := 0
	pay := sendPayment{id: "pay", calls: &calls}
	gate := openTestGate(t, ledgerPath(t), "p1", newClock())
	ctx := WithRunIdentity(context.Background(), RunIdentity{Key: "k", Actor: agent})
	_, err := New().WithGate(gate).Run(ctx, paymentGraph(t, pay), InProcess, nil)
	must(t, gate.Deny(pendingID(t, err), owner, "no"))
	if _, err := New().WithGate(gate).Run(ctx, paymentGraph(t, pay), InProcess, nil); !errors.Is(err, ErrApprovalDenied) || calls != 0 {
		t.Fatalf("denied: err=%v calls=%d", err, calls)
	}
}

func TestScheduler_EffectWithoutGateOrIdentityFailsClosed(t *testing.T) {
	calls := 0
	pay := sendPayment{id: "pay", calls: &calls}
	ctx := WithRunIdentity(context.Background(), RunIdentity{Key: "k", Actor: agent})
	if _, err := New().Run(ctx, paymentGraph(t, pay), InProcess, nil); !errors.Is(err, ErrUngatedEffect) {
		t.Fatalf("no gate: want ErrUngatedEffect, got %v", err)
	}
	gate := openTestGate(t, ledgerPath(t), "p1", newClock())
	if _, err := New().WithGate(gate).Run(context.Background(), paymentGraph(t, pay), InProcess, nil); !errors.Is(err, ErrUngatedEffect) {
		t.Fatalf("no identity: want ErrUngatedEffect, got %v", err)
	}
	if calls != 0 {
		t.Fatalf("ungated effect ran %d times", calls)
	}
}

// Review finding 10: run key and node ID cannot be spliced into another run's key.
func TestScheduler_RunKeysDoNotCollide(t *testing.T) {
	calls := 0
	gate := openTestGate(t, ledgerPath(t), "p1", newClock())
	runA := WithRunIdentity(context.Background(), RunIdentity{Key: "run-1/x", Actor: agent})
	runB := WithRunIdentity(context.Background(), RunIdentity{Key: "run-1", Actor: agent})
	_, errA := New().WithGate(gate).Run(runA, paymentGraph(t, sendPayment{id: "pay", calls: &calls}), InProcess, nil)
	_, errB := New().WithGate(gate).Run(runB, paymentGraph(t, sendPayment{id: "x/pay", calls: &calls}), InProcess, nil)
	if pendingID(t, errA) == pendingID(t, errB) {
		t.Fatal("two runs share one approval")
	}
}
