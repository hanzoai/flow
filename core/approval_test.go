package flow

import (
	"context"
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

// pendingID asserts err is a *PendingError and returns its approval ID.
func pendingID(t *testing.T, err error) string {
	t.Helper()
	var pe *PendingError
	if !errors.As(err, &pe) {
		t.Fatalf("want *PendingError, got %v", err)
	}
	return pe.Approval.ID
}

func TestApproval_BindsEveryField(t *testing.T) {
	c := newClock()
	g := openTestGate(t, ledgerPath(t), "policy-7", c)
	id := pendingID(t, g.Authorize(payment(100)))
	a, _ := g.Get(id)
	b := a.Binding
	want := Binding{Operation: "payment.send", Tenant: "acme", Actor: "agent:assistant", ActorKind: KindModel,
		Target: "iban:IE00BANK1", PolicyVersion: "policy-7", ExpiresAt: c.t.Add(time.Hour)}
	want.ParamsDigest, _ = ParamsDigest(map[string]any{"currency": "EUR", "amount": 100})
	if b != want {
		t.Fatalf("binding\n got %+v\nwant %+v", b, want)
	}
}

func TestApproval_ModelCannotApproveItsOwnAction(t *testing.T) {
	g := openTestGate(t, ledgerPath(t), "p1", newClock())
	id := pendingID(t, g.Authorize(payment(100)))
	if err := g.Approve(id, agent, "looks fine"); !errors.Is(err, ErrApprovalForbidden) {
		t.Fatalf("model self-approval: want ErrApprovalForbidden, got %v", err)
	}
	// Nor can a different model approve it, nor deny it.
	other := Principal{ID: "agent:reviewer", Tenant: "acme", Kind: KindModel}
	if err := g.Approve(id, other, ""); !errors.Is(err, ErrApprovalForbidden) {
		t.Fatalf("other model: want ErrApprovalForbidden, got %v", err)
	}
	if err := g.Deny(id, other, ""); !errors.Is(err, ErrApprovalForbidden) {
		t.Fatalf("model deny: want ErrApprovalForbidden, got %v", err)
	}
	// A service principal cannot decide either.
	svc := Principal{ID: "svc:scheduler", Tenant: "acme", Kind: KindService}
	if err := g.Approve(id, svc, ""); !errors.Is(err, ErrApprovalForbidden) {
		t.Fatalf("service approve: want ErrApprovalForbidden, got %v", err)
	}
	// Still pending, and the effect still may not run.
	pendingID(t, g.Authorize(payment(100)))
}

func TestApproval_ActorCannotApproveOwnActionEvenAsHuman(t *testing.T) {
	g := openTestGate(t, ledgerPath(t), "p1", newClock())
	req := payment(100)
	req.Actor = owner
	id := pendingID(t, g.Authorize(req))
	if err := g.Approve(id, owner, ""); !errors.Is(err, ErrApprovalForbidden) {
		t.Fatalf("human self-approval: want ErrApprovalForbidden, got %v", err)
	}
}

func TestApproval_OtherTenantCannotApprove(t *testing.T) {
	g := openTestGate(t, ledgerPath(t), "p1", newClock())
	id := pendingID(t, g.Authorize(payment(100)))
	mallory := Principal{ID: "user:mallory", Tenant: "globex", Kind: KindHuman}
	if err := g.Approve(id, mallory, ""); !errors.Is(err, ErrApprovalForbidden) {
		t.Fatalf("cross-tenant: want ErrApprovalForbidden, got %v", err)
	}
	if got := g.Pending("globex"); len(got) != 0 {
		t.Fatalf("other tenant sees %d pending approvals", len(got))
	}
}

func TestApproval_GrantRunsEffectExactlyOnce(t *testing.T) {
	g := openTestGate(t, ledgerPath(t), "p1", newClock())
	id := pendingID(t, g.Authorize(payment(100)))
	if err := g.Approve(id, owner, "ok"); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	if err := g.Authorize(payment(100)); err != nil {
		t.Fatalf("authorize after approval: %v", err)
	}
	// Duplicate trigger / retry with the same key: never a second run.
	if err := g.Authorize(payment(100)); !errors.Is(err, ErrAlreadyExecuted) {
		t.Fatalf("second authorize: want ErrAlreadyExecuted, got %v", err)
	}
	if err := g.Approve(id, owner, "again"); !errors.Is(err, ErrApprovalDecided) {
		t.Fatalf("re-approve consumed: want ErrApprovalDecided, got %v", err)
	}
}

func TestApproval_ChangedParamsOrTargetNeedNewApproval(t *testing.T) {
	g := openTestGate(t, ledgerPath(t), "p1", newClock())
	id := pendingID(t, g.Authorize(payment(100)))
	if err := g.Approve(id, owner, ""); err != nil {
		t.Fatal(err)
	}
	if other := pendingID(t, g.Authorize(payment(10000))); other == id {
		t.Fatal("changed amount reused the approval")
	}
	req := payment(100)
	req.Target = "iban:XX99EVIL"
	if other := pendingID(t, g.Authorize(req)); other == id {
		t.Fatal("changed target reused the approval")
	}
	req = payment(100)
	req.Operation = "payment.refund"
	if other := pendingID(t, g.Authorize(req)); other == id {
		t.Fatal("changed operation reused the approval")
	}
	// The approved one is untouched and still usable for exactly its binding.
	if err := g.Authorize(payment(100)); err != nil {
		t.Fatalf("original binding: %v", err)
	}
}

func TestApproval_ExpiryRequiresFreshDecision(t *testing.T) {
	c := newClock()
	g := openTestGate(t, ledgerPath(t), "p1", c)
	id := pendingID(t, g.Authorize(payment(100)))
	c.t = c.t.Add(time.Hour)
	if err := g.Approve(id, owner, ""); !errors.Is(err, ErrApprovalExpired) {
		t.Fatalf("approve after expiry: want ErrApprovalExpired, got %v", err)
	}
	// Approved but used too late: the grant lapses and a new decision is required.
	pendingID(t, g.Authorize(payment(100))) // re-requested with a new expiry
	if err := g.Approve(id, owner, ""); err != nil {
		t.Fatalf("approve renewed: %v", err)
	}
	c.t = c.t.Add(2 * time.Hour)
	pendingID(t, g.Authorize(payment(100)))
	if a, _ := g.Get(id); a.State != StatePending {
		t.Fatalf("lapsed grant state %s, want pending", a.State)
	}
}

func TestApproval_PolicyChangeInvalidatesApprovals(t *testing.T) {
	path, c := ledgerPath(t), newClock()
	g := openTestGate(t, path, "p1", c)
	id := pendingID(t, g.Authorize(payment(100)))
	g.Close()

	g2 := openTestGate(t, path, "p2", c)
	if err := g2.Approve(id, owner, ""); !errors.Is(err, ErrPolicyChanged) {
		t.Fatalf("approve under new policy: want ErrPolicyChanged, got %v", err)
	}
	if got := g2.Pending("acme"); len(got) != 0 {
		t.Fatalf("stale-policy approvals listed as pending: %d", len(got))
	}
	if newID := pendingID(t, g2.Authorize(payment(100))); newID == id {
		t.Fatal("new policy reused old approval id")
	}
}

func TestApproval_DeniedNeverRuns(t *testing.T) {
	g := openTestGate(t, ledgerPath(t), "p1", newClock())
	id := pendingID(t, g.Authorize(payment(100)))
	if err := g.Deny(id, owner, "not this supplier"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := g.Authorize(payment(100)); !errors.Is(err, ErrApprovalDenied) {
			t.Fatalf("after deny: want ErrApprovalDenied, got %v", err)
		}
	}
}

func TestApproval_SurvivesRestart(t *testing.T) {
	path, c := ledgerPath(t), newClock()
	g := openTestGate(t, path, "p1", c)
	id := pendingID(t, g.Authorize(payment(100)))
	g.Close() // crash/restart while the approval is pending

	g = openTestGate(t, path, "p1", c)
	pending := g.Pending("acme")
	if len(pending) != 1 || pending[0].ID != id {
		t.Fatalf("recovered pending = %+v, want %s", pending, id)
	}
	if err := g.Approve(id, owner, ""); err != nil {
		t.Fatal(err)
	}
	g.Close() // restart between approval and execution

	g = openTestGate(t, path, "p1", c)
	if err := g.Authorize(payment(100)); err != nil {
		t.Fatalf("authorize after restart: %v", err)
	}
	g.Close() // restart after the effect: the consumption is durable

	g = openTestGate(t, path, "p1", c)
	if err := g.Authorize(payment(100)); !errors.Is(err, ErrAlreadyExecuted) {
		t.Fatalf("after restart: want ErrAlreadyExecuted, got %v", err)
	}
}

func TestApproval_TornTailIsCutTamperedLedgerFailsClosed(t *testing.T) {
	path, c := ledgerPath(t), newClock()
	g := openTestGate(t, path, "p1", c)
	id := pendingID(t, g.Authorize(payment(100)))
	g.Close()

	// A crash mid-append leaves a partial line: it is cut off, the rest survives.
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"op":"decision","id":"` + id)
	f.Close()
	g = openTestGate(t, path, "p1", c)
	if a, _ := g.Get(id); a.State != StatePending {
		t.Fatalf("after torn tail: state %s, want pending", a.State)
	}
	g.Close()

	// A complete record forging a model's approval is rejected on open.
	f, _ = os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"op":"decision","id":"` + id + `","approver":{"id":"agent:assistant","tenant":"acme","kind":"model"},"approved":true,"at":"2026-03-29T00:31:00Z"}` + "\n")
	f.Close()
	if _, err := OpenGate(path, "p1", time.Hour, WithClock(c.now)); !errors.Is(err, ErrLedgerCorrupt) {
		t.Fatalf("forged model approval: want ErrLedgerCorrupt, got %v", err)
	}
}

func TestParamsDigest_Canonical(t *testing.T) {
	a, _ := ParamsDigest(map[string]any{"b": 1, "a": []any{"x", 2.5}})
	b, _ := ParamsDigest(map[string]any{"a": []any{"x", 2.5}, "b": 1})
	if a != b || !strings.HasPrefix(a, "sha256:") {
		t.Fatalf("key order changed digest: %s vs %s", a, b)
	}
	c, _ := ParamsDigest(map[string]any{"a": []any{"x", 2.5}, "b": 2})
	if a == c {
		t.Fatal("different params, same digest")
	}
	if _, err := ParamsDigest(func() {}); !errors.Is(err, ErrApprovalInvalid) {
		t.Fatalf("non-JSON params: want ErrApprovalInvalid, got %v", err)
	}
}

// --- scheduler integration ---

// sendPayment is an Effect step: it pays the amount on its input port and
// counts how many times the external effect actually happened.
type sendPayment struct {
	id    string
	calls *int
}

func (s sendPayment) ID() string   { return s.id }
func (s sendPayment) Ins() []Port  { return []Port{{Name: "in", Type: "text"}} }
func (s sendPayment) Outs() []Port { return []Port{{Name: "receipt", Type: "text"}} }
func (s sendPayment) Spec(in Inputs) (EffectSpec, error) {
	return EffectSpec{Operation: "payment.send", Target: "iban:IE00BANK1",
		Params: map[string]any{"memo": string(in["in"].(text))}}, nil
}
func (s sendPayment) Run(_ context.Context, in Inputs) (Outputs, error) {
	*s.calls++
	return Outputs{"receipt": text("paid " + string(in["in"].(text)))}, nil
}

func paymentGraph(t *testing.T, calls *int) *Graph {
	t.Helper()
	g := NewGraph()
	must(t, g.Add(source{id: "a", v: "invoice 42"}))
	must(t, g.Add(sendPayment{id: "pay", calls: calls}))
	must(t, g.Wire(PortRef{"a", "out"}, PortRef{"pay", "in"}))
	return g
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestScheduler_EffectWaitsForHumanThenRunsOnce(t *testing.T) {
	path, c := ledgerPath(t), newClock()
	calls := 0
	ctx := WithRunIdentity(context.Background(), RunIdentity{Key: "trigger-2026-03-29T01:00Z", Actor: agent})

	gate := openTestGate(t, path, "p1", c)
	_, err := New().WithGate(gate).Run(ctx, paymentGraph(t, &calls), InProcess, nil)
	id := pendingID(t, err)
	if calls != 0 {
		t.Fatalf("effect ran %d times before approval", calls)
	}
	gate.Close() // the runner restarts while waiting for the human

	gate = openTestGate(t, path, "p1", c)
	must(t, gate.Approve(id, owner, "pay it"))
	out, err := New().WithGate(gate).Run(ctx, paymentGraph(t, &calls), InProcess, nil)
	if err != nil {
		t.Fatalf("resume after approval: %v", err)
	}
	if got := out["pay.receipt"]; got != text("paid invoice 42") || calls != 1 {
		t.Fatalf("out=%v calls=%d", out, calls)
	}
	// The same trigger delivered again: no second payment.
	if _, err := New().WithGate(gate).Run(ctx, paymentGraph(t, &calls), InProcess, nil); !errors.Is(err, ErrAlreadyExecuted) {
		t.Fatalf("duplicate trigger: want ErrAlreadyExecuted, got %v", err)
	}
	if calls != 1 {
		t.Fatalf("effect ran %d times, want 1", calls)
	}
}

func TestScheduler_DeniedEffectFailsRun(t *testing.T) {
	calls := 0
	gate := openTestGate(t, ledgerPath(t), "p1", newClock())
	ctx := WithRunIdentity(context.Background(), RunIdentity{Key: "k", Actor: agent})
	_, err := New().WithGate(gate).Run(ctx, paymentGraph(t, &calls), InProcess, nil)
	must(t, gate.Deny(pendingID(t, err), owner, "no"))
	if _, err := New().WithGate(gate).Run(ctx, paymentGraph(t, &calls), InProcess, nil); !errors.Is(err, ErrApprovalDenied) || calls != 0 {
		t.Fatalf("denied: err=%v calls=%d", err, calls)
	}
}

func TestScheduler_EffectWithoutGateOrIdentityFailsClosed(t *testing.T) {
	calls := 0
	ctx := WithRunIdentity(context.Background(), RunIdentity{Key: "k", Actor: agent})
	if _, err := New().Run(ctx, paymentGraph(t, &calls), InProcess, nil); !errors.Is(err, ErrUngatedEffect) {
		t.Fatalf("no gate: want ErrUngatedEffect, got %v", err)
	}
	gate := openTestGate(t, ledgerPath(t), "p1", newClock())
	if _, err := New().WithGate(gate).Run(context.Background(), paymentGraph(t, &calls), InProcess, nil); !errors.Is(err, ErrUngatedEffect) {
		t.Fatalf("no identity: want ErrUngatedEffect, got %v", err)
	}
	if calls != 0 {
		t.Fatalf("ungated effect ran %d times", calls)
	}
}
