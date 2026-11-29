package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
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

// pending asserts err is a *PendingError and returns the approval to show.
func pending(t *testing.T, err error) Approval {
	t.Helper()
	var pe *PendingError
	if !errors.As(err, &pe) {
		t.Fatalf("want *PendingError, got %v", err)
	}
	return pe.Approval
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// approve requests req, has the owner approve exactly what was shown, and
// returns the approval.
func approve(t *testing.T, g *Gate, req EffectRequest) Approval {
	t.Helper()
	a := pending(t, authErr(g.Authorize(req)))
	must(t, g.Approve(a, owner, "ok"))
	return a
}

// execute authorizes req (already approved) and completes it with receipt.
func execute(t *testing.T, g *Gate, req EffectRequest, receipt any) {
	t.Helper()
	ae, err := g.Authorize(req)
	must(t, err)
	must(t, g.Complete(ae, receipt, nil))
}

func state(t *testing.T, g *Gate, id string) ApprovalState {
	t.Helper()
	a, ok := g.Get("acme", id)
	if !ok {
		t.Fatalf("no approval %s", id)
	}
	return a.State
}

func TestApproval_BindsEveryField(t *testing.T) {
	c := newClock()
	g := openTestGate(t, ledgerPath(t), "policy-7", c)
	a := pending(t, authErr(g.Authorize(payment(100))))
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
	a := pending(t, authErr(g.Authorize(payment(100))))
	if err := g.Approve(a, agent, "looks fine"); !errors.Is(err, ErrApprovalForbidden) {
		t.Fatalf("model self-approval: want ErrApprovalForbidden, got %v", err)
	}
	other := Principal{ID: "agent:reviewer", Tenant: "acme", Kind: KindModel}
	if err := g.Approve(a, other, ""); !errors.Is(err, ErrApprovalForbidden) {
		t.Fatalf("other model: want ErrApprovalForbidden, got %v", err)
	}
	if err := g.Deny(a, other, ""); !errors.Is(err, ErrApprovalForbidden) {
		t.Fatalf("model deny: want ErrApprovalForbidden, got %v", err)
	}
	svc := Principal{ID: "svc:scheduler", Tenant: "acme", Kind: KindService}
	if err := g.Approve(a, svc, ""); !errors.Is(err, ErrApprovalForbidden) {
		t.Fatalf("service approve: want ErrApprovalForbidden, got %v", err)
	}
	pending(t, authErr(g.Authorize(payment(100))))
}

func TestApproval_ActorCannotApproveOwnActionEvenAsHuman(t *testing.T) {
	g := openTestGate(t, ledgerPath(t), "p1", newClock())
	req := payment(100)
	req.Actor = owner
	a := pending(t, authErr(g.Authorize(req)))
	if err := g.Approve(a, owner, ""); !errors.Is(err, ErrApprovalForbidden) {
		t.Fatalf("human self-approval: want ErrApprovalForbidden, got %v", err)
	}
}

func TestApproval_NonCanonicalIdentityRefused(t *testing.T) {
	g := openTestGate(t, ledgerPath(t), "p1", newClock())
	req := payment(100)
	req.Actor = owner
	a := pending(t, authErr(g.Authorize(req)))
	for _, alias := range []string{"user:James", "user:james ", "user:ja​mes", ""} {
		p := Principal{ID: alias, Tenant: "acme", Kind: KindHuman}
		if err := g.Approve(a, p, ""); !errors.Is(err, ErrApprovalInvalid) {
			t.Fatalf("alias %q: want ErrApprovalInvalid, got %v", alias, err)
		}
	}
	bad := payment(100)
	bad.Actor.ID = "Agent:Assistant"
	if err := authErr(g.Authorize(bad)); !errors.Is(err, ErrApprovalInvalid) {
		t.Fatalf("non-canonical actor: want ErrApprovalInvalid, got %v", err)
	}
}

func TestApproval_OtherTenantCannotApproveOrSee(t *testing.T) {
	g := openTestGate(t, ledgerPath(t), "p1", newClock())
	a := pending(t, authErr(g.Authorize(payment(100))))
	mallory := Principal{ID: "user:mallory", Tenant: "globex", Kind: KindHuman}
	if err := g.Approve(a, mallory, ""); !errors.Is(err, ErrApprovalUnknown) {
		t.Fatalf("cross-tenant: want ErrApprovalUnknown, got %v", err)
	}
	if got := g.Pending("globex"); len(got) != 0 {
		t.Fatalf("other tenant sees %d pending approvals", len(got))
	}
	if _, ok := g.Get("globex", a.ID); ok {
		t.Fatal("other tenant can Get the approval")
	}
	if err := g.Resolve("globex", a.ID, mallory, nil, nil); !errors.Is(err, ErrApprovalUnknown) {
		t.Fatalf("cross-tenant resolve: want ErrApprovalUnknown, got %v", err)
	}
}

func TestApproval_ExecutesApprovedParamsExactlyOnce(t *testing.T) {
	g := openTestGate(t, ledgerPath(t), "p1", newClock())
	a := approve(t, g, payment(100))
	ae, err := g.Authorize(payment(100))
	must(t, err)
	if !ae.Valid() || ae.ApprovalID() != a.ID || ae.Operation() != "payment.send" || ae.Target() != "iban:IE00BANK1" || ae.Approver() != owner {
		t.Fatalf("approved effect = %+v", ae)
	}
	if p := ae.Params().(map[string]any); p["amount"] != json.Number("100") || p["currency"] != "EUR" {
		t.Fatalf("params = %#v", p)
	}
	// A concurrent duplicate while it runs is told it is in flight, not unknown.
	if _, err := g.Authorize(payment(100)); !errors.Is(err, ErrInFlight) {
		t.Fatalf("while executing: want ErrInFlight, got %v", err)
	}
	must(t, g.Complete(ae, map[string]any{"bank_ref": "TX-1"}, nil))
	_, err = g.Authorize(payment(100))
	var done *ExecutedError
	if !errors.As(err, &done) || !errors.Is(err, ErrAlreadyExecuted) || done.Receipt.(map[string]any)["bank_ref"] != "TX-1" {
		t.Fatalf("after done: want *ExecutedError with receipt, got %v", err)
	}
	if err := g.Complete(ae, nil, nil); !errors.Is(err, ErrApprovalInvalid) {
		t.Fatalf("second Complete: want ErrApprovalInvalid, got %v", err)
	}
	if err := g.Complete(ApprovedEffect{id: a.ID}, nil, nil); !errors.Is(err, ErrApprovalInvalid) {
		t.Fatalf("forged ApprovedEffect: want ErrApprovalInvalid, got %v", err)
	}
	if err := g.Approve(a, owner, "again"); !errors.Is(err, ErrApprovalDecided) {
		t.Fatalf("re-approve: want ErrApprovalDecided, got %v", err)
	}
}

// One key, one effect: drifted params, operation, target or actor under a
// used key never earn a second approval.
func TestApproval_KeyReuseForDifferentEffectFails(t *testing.T) {
	g := openTestGate(t, ledgerPath(t), "p1", newClock())
	approve(t, g, payment(100))
	execute(t, g, payment(100), "ok")
	for name, mut := range map[string]func(*EffectRequest){
		"params":    func(r *EffectRequest) { r.Params = map[string]any{"amount": 10000, "currency": "EUR"} },
		"float":     func(r *EffectRequest) { r.Params = map[string]any{"amount": 100.5, "currency": "EUR"} },
		"target":    func(r *EffectRequest) { r.Target = "iban:xx99evil" },
		"operation": func(r *EffectRequest) { r.Operation = "payment.refund" },
		"actor":     func(r *EffectRequest) { r.Actor.ID = "agent:assistant-v2" },
		"kind":      func(r *EffectRequest) { r.Actor.Kind = KindService },
	} {
		r := payment(100)
		mut(&r)
		if _, err := g.Authorize(r); !errors.Is(err, ErrBindingMismatch) {
			t.Fatalf("%s drift: want ErrBindingMismatch, got %v", name, err)
		}
	}
	// Drift while still pending is refused too, and the pending one is untouched.
	req := payment(1)
	req.Key = "run-2/pay"
	a := pending(t, authErr(g.Authorize(req)))
	req.Params = map[string]any{"amount": 2, "currency": "EUR"}
	if _, err := g.Authorize(req); !errors.Is(err, ErrBindingMismatch) {
		t.Fatalf("pending drift: want ErrBindingMismatch, got %v", err)
	}
	if b, _ := g.Get("acme", a.ID); b.State != StatePending || b.Params != `{"amount":1,"currency":"EUR"}` {
		t.Fatalf("pending approval changed: %+v", b)
	}
}

func TestApproval_PolicyBumpNeverRepeatsExecutedEffect(t *testing.T) {
	path, c := ledgerPath(t), newClock()
	g := openTestGate(t, path, "p1", c)
	approve(t, g, payment(100))
	execute(t, g, payment(100), "ok")
	g.Close()
	g = openTestGate(t, path, "p2", c)
	if _, err := g.Authorize(payment(100)); !errors.Is(err, ErrAlreadyExecuted) {
		t.Fatalf("after policy bump: want ErrAlreadyExecuted, got %v", err)
	}
}

func TestApproval_PolicyChangeNeedsFreshDecision(t *testing.T) {
	path, c := ledgerPath(t), newClock()
	g := openTestGate(t, path, "p1", c)
	pend := pending(t, authErr(g.Authorize(payment(100))))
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
	again := pending(t, authErr(g.Authorize(req)))
	if again.ID != appr.ID || again.Binding.PolicyVersion != "p2" {
		t.Fatalf("re-request %+v", again)
	}
	must(t, g.Approve(again, owner, "still fine"))
	_, err := g.Authorize(req)
	must(t, err)
}

// A decision names the binding the human saw: if the trigger re-requested it
// (new policy or expiry) in the meantime, the stale click is refused.
func TestApproval_DecisionOnStaleBindingRefused(t *testing.T) {
	path, c := ledgerPath(t), newClock()
	g := openTestGate(t, path, "p1", c)
	shown := pending(t, authErr(g.Authorize(payment(100))))
	c.t = c.t.Add(time.Hour)
	current := pending(t, authErr(g.Authorize(payment(100)))) // lapsed: re-requested
	if err := g.Approve(shown, owner, ""); !errors.Is(err, ErrApprovalStale) {
		t.Fatalf("stale shown approval: want ErrApprovalStale, got %v", err)
	}
	tampered := current
	tampered.Params = `{"amount":1,"currency":"EUR"}`
	if err := g.Approve(tampered, owner, ""); !errors.Is(err, ErrApprovalStale) {
		t.Fatalf("tampered params: want ErrApprovalStale, got %v", err)
	}
	must(t, g.Approve(current, owner, ""))
}

func TestApproval_ExpiryRequiresFreshDecision(t *testing.T) {
	c := newClock()
	g := openTestGate(t, ledgerPath(t), "p1", c)
	a := pending(t, authErr(g.Authorize(payment(100))))
	c.t = c.t.Add(time.Hour)
	if err := g.Approve(a, owner, ""); !errors.Is(err, ErrApprovalExpired) {
		t.Fatalf("approve at expiry: want ErrApprovalExpired, got %v", err)
	}
	a = pending(t, authErr(g.Authorize(payment(100)))) // re-requested with a new expiry
	c.t = c.t.Add(59 * time.Minute)
	must(t, g.Approve(a, owner, "")) // the use window runs from the decision
	c.t = c.t.Add(59 * time.Minute)
	if b, _ := g.Get("acme", a.ID); b.State != StateApproved || !b.UseBy.Equal(c.t.Add(time.Minute)) {
		t.Fatalf("approved state %+v", b)
	}
	c.t = c.t.Add(time.Minute)
	pending(t, authErr(g.Authorize(payment(100)))) // unused grant lapsed
	if s := state(t, g, a.ID); s != StatePending {
		t.Fatalf("lapsed grant state %s, want pending", s)
	}
}

func TestApproval_DeniedNeverRuns(t *testing.T) {
	g := openTestGate(t, ledgerPath(t), "p1", newClock())
	a := pending(t, authErr(g.Authorize(payment(100))))
	must(t, g.Deny(a, owner, "not this supplier"))
	for i := 0; i < 2; i++ {
		if _, err := g.Authorize(payment(100)); !errors.Is(err, ErrApprovalDenied) {
			t.Fatalf("after deny: want ErrApprovalDenied, got %v", err)
		}
	}
}

func TestApproval_FailedEffectIsNotRetriedUnderSameKey(t *testing.T) {
	g := openTestGate(t, ledgerPath(t), "p1", newClock())
	approve(t, g, payment(100))
	ae, err := g.Authorize(payment(100))
	must(t, err)
	must(t, g.Complete(ae, nil, errors.New("bank timeout")))
	if _, err := g.Authorize(payment(100)); !errors.Is(err, ErrEffectFailed) || !strings.Contains(err.Error(), "bank timeout") {
		t.Fatalf("after failure: want ErrEffectFailed, got %v", err)
	}
}

func TestApproval_UnrecordableReceiptIsRecordedAsFailed(t *testing.T) {
	g := openTestGate(t, ledgerPath(t), "p1", newClock())
	approve(t, g, payment(100))
	ae, err := g.Authorize(payment(100))
	must(t, err)
	if err := g.Complete(ae, struct{ X int }{1}, nil); !errors.Is(err, ErrApprovalInvalid) {
		t.Fatalf("bad receipt: want ErrApprovalInvalid, got %v", err)
	}
	if _, err := g.Authorize(payment(100)); !errors.Is(err, ErrEffectFailed) || !strings.Contains(err.Error(), "reconcile") {
		t.Fatalf("after bad receipt: want ErrEffectFailed, got %v", err)
	}
}

func TestApproval_SurvivesRestart(t *testing.T) {
	path, c := ledgerPath(t), newClock()
	g := openTestGate(t, path, "p1", c)
	a := pending(t, authErr(g.Authorize(payment(100))))
	g.Close() // restart while pending

	g = openTestGate(t, path, "p1", c)
	p := g.Pending("acme")
	if len(p) != 1 || p[0].ID != a.ID {
		t.Fatalf("recovered pending = %+v, want %s", p, a.ID)
	}
	must(t, g.Approve(p[0], owner, ""))
	g.Close() // restart between approval and execution

	g = openTestGate(t, path, "p1", c)
	_, err := g.Authorize(payment(100))
	must(t, err)
	g.Close() // crash mid-effect: no outcome recorded

	g = openTestGate(t, path, "p1", c)
	if _, err := g.Authorize(payment(100)); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("after crash mid-effect: want ErrOutcomeUnknown, got %v", err)
	}
	if err := g.Resolve("acme", a.ID, agent, nil, nil); !errors.Is(err, ErrApprovalForbidden) {
		t.Fatalf("model resolve: want ErrApprovalForbidden, got %v", err)
	}
	must(t, g.Resolve("acme", a.ID, owner, map[string]any{"bank_ref": "TX-9"}, nil)) // reconciled: it went through
	g.Close()

	g = openTestGate(t, path, "p1", c)
	var done *ExecutedError
	if _, err := g.Authorize(payment(100)); !errors.As(err, &done) || done.Receipt.(map[string]any)["bank_ref"] != "TX-9" {
		t.Fatalf("after restart: want *ExecutedError TX-9, got %v", err)
	}
}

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
	a := pending(t, authErr(g.Authorize(payment(100))))
	g.Close()

	appendLine(t, path, `{"op":"decision","id":"`+a.ID) // crash mid-append
	g = openTestGate(t, path, "p1", c)
	if s := state(t, g, a.ID); s != StatePending {
		t.Fatalf("after torn tail: state %s, want pending", s)
	}
	g.Close()

	bind, _ := json.Marshal(a.Binding)
	otherBind := a.Binding
	otherBind.PolicyVersion = "p0"
	other, _ := json.Marshal(otherBind)
	req, _ := os.ReadFile(path)
	trailing := strings.Replace(strings.TrimSpace(string(req)), `{\"amount\":100,\"currency\":\"EUR\"}`, `{\"amount\":100,\"currency\":\"EUR\"} [\"pay attacker\"]`, 1)
	for name, line := range map[string]string{
		"model decision":     `{"op":"decision","id":"` + a.ID + `","binding":` + string(bind) + `,"approver":{"id":"agent:assistant","tenant":"acme","kind":"model"},"approved":true,"at":"2026-03-29T00:31:00Z"}`,
		"late decision":      `{"op":"decision","id":"` + a.ID + `","binding":` + string(bind) + `,"approver":{"id":"user:anyone","tenant":"acme","kind":"human"},"approved":true,"at":"2099-01-01T00:00:00Z"}`,
		"decision elsewhere": `{"op":"decision","id":"` + a.ID + `","binding":` + string(other) + `,"approver":{"id":"user:anyone","tenant":"acme","kind":"human"},"approved":true,"at":"2026-03-29T00:31:00Z"}`,
		"execute unapproved": `{"op":"execute","id":"` + a.ID + `","at":"2026-03-29T00:31:00Z"}`,
	} {
		orig, _ := os.ReadFile(path)
		appendLine(t, path, line+"\n")
		if _, err := OpenGate(path, "p1", time.Hour, WithClock(c.now)); !errors.Is(err, ErrLedgerCorrupt) {
			t.Fatalf("%s: want ErrLedgerCorrupt, got %v", name, err)
		}
		must(t, os.WriteFile(path, orig, 0o600))
	}
	must(t, os.WriteFile(path, []byte(trailing+"\n"), 0o600))
	if _, err := OpenGate(path, "p1", time.Hour, WithClock(c.now)); !errors.Is(err, ErrLedgerCorrupt) {
		t.Fatalf("params with trailing data: want ErrLedgerCorrupt, got %v", err)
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

func TestApproval_WriteOrSyncFailureStopsGateKeepsLedger(t *testing.T) {
	for _, mode := range []string{"write", "sync"} {
		t.Run(mode, func(t *testing.T) {
			path, c := ledgerPath(t), newClock()
			g := openTestGate(t, path, "p1", c)
			a := pending(t, authErr(g.Authorize(payment(100))))
			g.f = &failingFile{ledgerFile: g.f, failWrite: mode == "write", failSync: mode == "sync"}
			if err := g.Approve(a, owner, ""); !errors.Is(err, ErrGateBroken) {
				t.Fatalf("failed append: want ErrGateBroken, got %v", err)
			}
			if s := state(t, g, a.ID); s != StatePending {
				t.Fatalf("memory ran ahead of disk: %s", s)
			}
			if _, err := g.Authorize(payment(100)); !errors.Is(err, ErrGateBroken) {
				t.Fatalf("after failure: want ErrGateBroken, got %v", err)
			}
			g.Close()
			g = openTestGate(t, path, "p1", c)
			s := state(t, g, a.ID)
			// A failed write leaves nothing; a failed sync may still have landed.
			if (mode == "write" && s != StatePending) || (mode == "sync" && s != StateApproved && s != StatePending) {
				t.Fatalf("%s: reopened state %s", mode, s)
			}
		})
	}
}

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
	r = payment(strings.Repeat("9", maxJSONLen))
	if _, err := g.Authorize(r); !errors.Is(err, ErrApprovalInvalid) {
		t.Fatalf("huge params: want ErrApprovalInvalid, got %v", err)
	}
}

func TestApproval_CompleteOnlyAcceptsOwnRelease(t *testing.T) {
	g1 := openTestGate(t, ledgerPath(t), "p1", newClock())
	g2 := openTestGate(t, ledgerPath(t), "p1", newClock())
	approve(t, g1, payment(100))
	approve(t, g2, payment(100))
	ae1, err := g1.Authorize(payment(100))
	must(t, err)
	_, err = g2.Authorize(payment(100)) // same id, in flight in g2 too
	must(t, err)
	if err := g2.Complete(ae1, "ok", nil); !errors.Is(err, ErrApprovalInvalid) {
		t.Fatalf("other gate's release: want ErrApprovalInvalid, got %v", err)
	}
}

func TestApproval_GetReturnsCopy(t *testing.T) {
	g := openTestGate(t, ledgerPath(t), "p1", newClock())
	a := approve(t, g, payment(100))
	b, _ := g.Get("acme", a.ID)
	b.Approver.ID = "agent:assistant"
	if c, _ := g.Get("acme", a.ID); c.Approver.ID != owner.ID {
		t.Fatal("Get leaked internal approver")
	}
}

func TestCanonicalParams(t *testing.T) {
	c1, a, _ := CanonicalParams(map[string]any{"b": 1, "a": []any{"x<&>", 2.5}})
	_, b, _ := CanonicalParams(map[string]any{"a": []any{"x<&>", 2.5}, "b": 1})
	if a != b || !strings.HasPrefix(a, "sha256:") || string(c1) != `{"a":["x<&>",2.5],"b":1}` {
		t.Fatalf("canonical: %s %s %s", c1, a, b)
	}
	if _, c, _ := CanonicalParams(map[string]any{"a": []any{"x<&>", 2.5}, "b": 2}); a == c {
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
func (s sendPayment) Execute(_ context.Context, ae ApprovedEffect) (any, error) {
	*s.calls++
	if s.fail != nil {
		return nil, s.fail
	}
	p := ae.Params().(map[string]any)
	return map[string]any{"paid": p["amount"], "memo": p["memo"], "approver": ae.Approver().ID}, nil
}
func (s sendPayment) Emit(receipt any) (Outputs, error) {
	r := receipt.(map[string]any)
	return Outputs{"receipt": text("paid " + r["paid"].(json.Number).String() + " for " + r["memo"].(string))}, nil
}

func paymentGraph(t *testing.T, pays ...sendPayment) *Graph {
	t.Helper()
	g := NewGraph()
	must(t, g.Add(source{id: "a", v: "invoice 42"}))
	from := PortRef{"a", "out"}
	for _, pay := range pays {
		must(t, g.AddEffect(pay))
		must(t, g.Wire(from, PortRef{pay.id, "in"}))
		from = PortRef{pay.id, "receipt"}
	}
	return g
}

func runCtx(key string) context.Context {
	return WithRunIdentity(context.Background(), RunIdentity{Graph: "flow-1@rev3", Key: key, Actor: agent})
}

func TestScheduler_EffectWaitsForHumanThenRunsOnce(t *testing.T) {
	path, c := ledgerPath(t), newClock()
	calls := 0
	pay := sendPayment{id: "pay", calls: &calls}
	ctx := runCtx("trigger-2026-03-29T01:00Z")

	gate := openTestGate(t, path, "p1", c)
	_, err := New().WithGate(gate).Run(ctx, paymentGraph(t, pay), InProcess, nil)
	shown := pending(t, err)
	if calls != 0 {
		t.Fatalf("effect ran %d times before approval", calls)
	}
	gate.Close() // the runner restarts while waiting for the human

	gate = openTestGate(t, path, "p1", c)
	must(t, gate.Approve(shown, owner, "pay it"))
	out, err := New().WithGate(gate).Run(ctx, paymentGraph(t, pay), InProcess, nil)
	must(t, err)
	if got := out["pay.receipt"]; got != text("paid 42 for invoice 42") || calls != 1 {
		t.Fatalf("out=%v calls=%d", out, calls)
	}
	// The same trigger delivered again: no second payment, same outputs.
	again, err := New().WithGate(gate).Run(ctx, paymentGraph(t, pay), InProcess, nil)
	must(t, err)
	if again["pay.receipt"] != out["pay.receipt"] || calls != 1 {
		t.Fatalf("duplicate trigger: out=%v calls=%d", again, calls)
	}
}

// Review round 2, blocker: a graph with two effects resumes past the first
// once it has executed, instead of dead-ending on it.
func TestScheduler_MultiEffectGraphResumes(t *testing.T) {
	path, c := ledgerPath(t), newClock()
	calls1, calls2 := 0, 0
	g := func() *Graph {
		return paymentGraph(t, sendPayment{id: "pay1", calls: &calls1}, sendPayment{id: "pay2", calls: &calls2})
	}
	ctx := runCtx("k")
	gate := openTestGate(t, path, "p1", c)
	_, err := New().WithGate(gate).Run(ctx, g(), InProcess, nil)
	must(t, gate.Approve(pending(t, err), owner, ""))
	_, err = New().WithGate(gate).Run(ctx, g(), InProcess, nil)
	second := pending(t, err) // pay1 ran; pay2 waits
	gate.Close()

	gate = openTestGate(t, path, "p1", c)
	must(t, gate.Approve(second, owner, ""))
	out, err := New().WithGate(gate).Run(ctx, g(), InProcess, nil)
	must(t, err)
	if calls1 != 1 || calls2 != 1 || out["pay2.receipt"] != text("paid 42 for paid 42 for invoice 42") {
		t.Fatalf("calls1=%d calls2=%d out=%v", calls1, calls2, out)
	}
}

func TestScheduler_EffectFailureIsJournaled(t *testing.T) {
	calls := 0
	pay := sendPayment{id: "pay", calls: &calls, fail: errors.New("card declined")}
	gate := openTestGate(t, ledgerPath(t), "p1", newClock())
	ctx := runCtx("k")
	_, err := New().WithGate(gate).Run(ctx, paymentGraph(t, pay), InProcess, nil)
	must(t, gate.Approve(pending(t, err), owner, ""))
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
	ctx := runCtx("k")
	_, err := New().WithGate(gate).Run(ctx, paymentGraph(t, pay), InProcess, nil)
	must(t, gate.Deny(pending(t, err), owner, "no"))
	if _, err := New().WithGate(gate).Run(ctx, paymentGraph(t, pay), InProcess, nil); !errors.Is(err, ErrApprovalDenied) || calls != 0 {
		t.Fatalf("denied: err=%v calls=%d", err, calls)
	}
}

func TestScheduler_EffectWithoutGateOrIdentityFailsClosed(t *testing.T) {
	calls := 0
	pay := sendPayment{id: "pay", calls: &calls}
	if _, err := New().Run(runCtx("k"), paymentGraph(t, pay), InProcess, nil); !errors.Is(err, ErrUngatedEffect) {
		t.Fatalf("no gate: want ErrUngatedEffect, got %v", err)
	}
	gate := openTestGate(t, ledgerPath(t), "p1", newClock())
	for name, ctx := range map[string]context.Context{
		"no identity": context.Background(),
		"no graph":    WithRunIdentity(context.Background(), RunIdentity{Key: "k", Actor: agent}),
	} {
		if _, err := New().WithGate(gate).Run(ctx, paymentGraph(t, pay), InProcess, nil); !errors.Is(err, ErrUngatedEffect) {
			t.Fatalf("%s: want ErrUngatedEffect, got %v", name, err)
		}
	}
	if calls != 0 {
		t.Fatalf("ungated effect ran %d times", calls)
	}
}

// Run key, node ID and graph cannot be spliced into another effect's key.
func TestScheduler_EffectKeysDoNotCollide(t *testing.T) {
	calls := 0
	gate := openTestGate(t, ledgerPath(t), "p1", newClock())
	ids := map[string]bool{}
	for _, c := range []struct {
		graph, key, node string
	}{{"g", "run-1/x", "pay"}, {"g", "run-1", "x/pay"}, {"g2", "run-1", "pay"}, {"g", "run-1", "pay"}} {
		ctx := WithRunIdentity(context.Background(), RunIdentity{Graph: c.graph, Key: c.key, Actor: agent})
		_, err := New().WithGate(gate).Run(ctx, paymentGraph(t, sendPayment{id: c.node, calls: &calls}), InProcess, nil)
		ids[pending(t, err).ID] = true
	}
	if len(ids) != 4 {
		t.Fatalf("%d distinct approvals for 4 distinct effects", len(ids))
	}
}

// --- round 3: recovery and usability ---

// flakyPayment's Execute returns err for its first call, then succeeds; a
// panicking one panics.
type flakyPayment struct {
	sendPayment
	first  error
	panics bool
}

func (f flakyPayment) Execute(ctx context.Context, ae ApprovedEffect) (any, error) {
	if f.panics {
		*f.calls++
		panic("driver bug")
	}
	if *f.calls == 0 && f.first != nil {
		*f.calls++
		return nil, f.first
	}
	return f.sendPayment.Execute(ctx, ae)
}

func flakyGraph(t *testing.T, f Effect) *Graph {
	t.Helper()
	g := NewGraph()
	must(t, g.Add(source{id: "a", v: "invoice 42"}))
	must(t, g.AddEffect(f))
	must(t, g.Wire(PortRef{"a", "out"}, PortRef{f.ID(), "in"}))
	return g
}

func approvedRun(t *testing.T, gate *Gate, g *Graph) context.Context {
	t.Helper()
	ctx := runCtx("k")
	_, err := New().WithGate(gate).Run(ctx, g, InProcess, nil)
	must(t, gate.Approve(pending(t, err), owner, ""))
	return ctx
}

func TestScheduler_NotPerformedStaysApprovedAndRetries(t *testing.T) {
	calls := 0
	f := flakyPayment{sendPayment: sendPayment{id: "pay", calls: &calls},
		first: fmt.Errorf("%w: connection refused", ErrNotPerformed)}
	gate := openTestGate(t, ledgerPath(t), "p1", newClock())
	ctx := approvedRun(t, gate, flakyGraph(t, f))
	if _, err := New().WithGate(gate).Run(ctx, flakyGraph(t, f), InProcess, nil); !errors.Is(err, ErrNotPerformed) {
		t.Fatalf("first attempt: want ErrNotPerformed, got %v", err)
	}
	out, err := New().WithGate(gate).Run(ctx, flakyGraph(t, f), InProcess, nil)
	must(t, err)
	if out["pay.receipt"] != text("paid 42 for invoice 42") || calls != 2 {
		t.Fatalf("retry: out=%v calls=%d", out, calls)
	}
}

func TestScheduler_CancelledBeforeExecuteIsNotPerformed(t *testing.T) {
	calls := 0
	pay := sendPayment{id: "pay", calls: &calls}
	gate := openTestGate(t, ledgerPath(t), "p1", newClock())
	ctx := approvedRun(t, gate, paymentGraph(t, pay))
	// The run is cancelled after the gate released the effect, before Execute.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := New().WithGate(gate).runEffect(cctx, "pay", pay, Inputs{"in": text("invoice 42")}); !errors.Is(err, context.Canceled) || calls != 0 {
		t.Fatalf("cancelled: err=%v calls=%d", err, calls)
	}
	_, err := New().WithGate(gate).Run(ctx, paymentGraph(t, pay), InProcess, nil)
	must(t, err)
	if calls != 1 {
		t.Fatalf("calls=%d, want 1", calls)
	}
}

func TestScheduler_UnknownOutcomeIsListedAndResolvable(t *testing.T) {
	for name, first := range map[string]error{
		"unknown":   fmt.Errorf("%w: socket closed after send", ErrOutcomeUnknown),
		"cancelled": fmt.Errorf("bank call: %w", context.Canceled),
	} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			f := flakyPayment{sendPayment: sendPayment{id: "pay", calls: &calls}, first: first}
			gate := openTestGate(t, ledgerPath(t), "p1", newClock())
			ctx := approvedRun(t, gate, flakyGraph(t, f))
			New().WithGate(gate).Run(ctx, flakyGraph(t, f), InProcess, nil)
			if _, err := New().WithGate(gate).Run(ctx, flakyGraph(t, f), InProcess, nil); !errors.Is(err, ErrOutcomeUnknown) || calls != 1 {
				t.Fatalf("re-run: err=%v calls=%d", err, calls)
			}
			stuck := gate.List("acme", StateExecuting)
			if len(stuck) != 1 {
				t.Fatalf("List(executing) = %d", len(stuck))
			}
			must(t, gate.Resolve("acme", stuck[0].ID, owner, map[string]any{"paid": 42, "memo": "invoice 42"}, nil))
			out, err := New().WithGate(gate).Run(ctx, flakyGraph(t, f), InProcess, nil)
			must(t, err)
			if out["pay.receipt"] != text("paid 42 for invoice 42") || calls != 1 {
				t.Fatalf("after resolve: out=%v calls=%d", out, calls)
			}
		})
	}
}

func TestScheduler_PanicInExecuteBecomesUnknownNotStuck(t *testing.T) {
	calls := 0
	f := flakyPayment{sendPayment: sendPayment{id: "pay", calls: &calls}, panics: true}
	gate := openTestGate(t, ledgerPath(t), "p1", newClock())
	ctx := approvedRun(t, gate, flakyGraph(t, f))
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("panic swallowed")
			}
		}()
		New().WithGate(gate).Run(ctx, flakyGraph(t, f), InProcess, nil)
	}()
	if _, err := New().WithGate(gate).Run(ctx, flakyGraph(t, f), InProcess, nil); !errors.Is(err, ErrOutcomeUnknown) || calls != 1 {
		t.Fatalf("after panic: err=%v calls=%d", err, calls)
	}
	if len(gate.List("acme", StateExecuting)) != 1 {
		t.Fatal("panicked effect not listed for reconciliation")
	}
}

// A UI that parses expires_at into a millisecond-precision time and echoes the
// approval back is not refused as stale, even with a nanosecond clock.
func TestApproval_SurvivesMillisecondClientRoundTrip(t *testing.T) {
	c := &clock{t: time.Date(2026, 3, 29, 0, 30, 0, 123456789, time.UTC)}
	g := openTestGate(t, ledgerPath(t), "p1", c)
	shown := pending(t, authErr(g.Authorize(payment(100))))
	wire, _ := json.Marshal(shown)
	var m map[string]any
	must(t, json.Unmarshal(wire, &m))
	b := m["binding"].(map[string]any)
	exp, err := time.Parse(time.RFC3339Nano, b["expires_at"].(string))
	must(t, err)
	b["expires_at"] = exp.In(time.FixedZone("IST", 3600)).Format("2006-01-02T15:04:05.000Z07:00") // like JS Date, local zone
	wire, _ = json.Marshal(m)
	var echoed Approval
	must(t, json.Unmarshal(wire, &echoed))
	must(t, g.Approve(echoed, owner, ""))
}

func TestApproval_ClosedGateRefusesWork(t *testing.T) {
	g, err := OpenGate(ledgerPath(t), "p1", time.Hour)
	must(t, err)
	must(t, g.Close())
	must(t, g.Close())
	if _, err := g.Authorize(payment(1)); !errors.Is(err, ErrGateClosed) {
		t.Fatalf("after close: want ErrGateClosed, got %v", err)
	}
}

// --- round 4 ---

func TestApproval_UsedHandleCannotCompleteALaterRelease(t *testing.T) {
	g := openTestGate(t, ledgerPath(t), "p1", newClock())
	approve(t, g, payment(100))
	ae1, err := g.Authorize(payment(100))
	must(t, err)
	must(t, g.Complete(ae1, nil, ErrNotPerformed))
	ae2, err := g.Authorize(payment(100)) // attempt 2 executing
	must(t, err)
	for _, late := range []error{ErrNotPerformed, nil} {
		if err := g.Complete(ae1, map[string]any{"late": true}, late); !errors.Is(err, ErrApprovalInvalid) {
			t.Fatalf("stale handle (%v): want ErrApprovalInvalid, got %v", late, err)
		}
	}
	if _, err := g.Authorize(payment(100)); !errors.Is(err, ErrInFlight) {
		t.Fatalf("while attempt 2 runs: want ErrInFlight, got %v", err)
	}
	must(t, g.Complete(ae2, "ok", nil))
}

func TestApproval_UnknownWinsOverNotPerformed(t *testing.T) {
	g := openTestGate(t, ledgerPath(t), "p1", newClock())
	approve(t, g, payment(100))
	ae, err := g.Authorize(payment(100))
	must(t, err)
	both := errors.Join(fmt.Errorf("leg1: %w", ErrNotPerformed), fmt.Errorf("leg2: %w", ErrOutcomeUnknown))
	must(t, g.Complete(ae, nil, both))
	if _, err := g.Authorize(payment(100)); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("joined error: want ErrOutcomeUnknown, got %v", err)
	}
}

func TestScheduler_GoexitInExecuteBecomesUnknown(t *testing.T) {
	calls := 0
	pay := sendPayment{id: "pay", calls: &calls}
	gate := openTestGate(t, ledgerPath(t), "p1", newClock())
	ctx := approvedRun(t, gate, paymentGraph(t, pay))
	done := make(chan struct{})
	go func() {
		defer close(done)
		New().WithGate(gate).Run(ctx, flakyGraph(t, goexitPayment{pay}), InProcess, nil)
	}()
	<-done
	if got := gate.List("acme", StateExecuting); len(got) != 1 {
		t.Fatalf("Goexit effect not released for reconciliation: %d", len(got))
	}
}

type goexitPayment struct{ sendPayment }

func (g goexitPayment) Execute(context.Context, ApprovedEffect) (any, error) {
	runtime.Goexit()
	return nil, nil
}

func TestOpenGate_RejectsSubSecondTTL(t *testing.T) {
	if _, err := OpenGate(ledgerPath(t), "p1", time.Hour+time.Nanosecond); !errors.Is(err, ErrApprovalInvalid) {
		t.Fatalf("sub-second ttl: want ErrApprovalInvalid, got %v", err)
	}
}

func TestApproval_NotPerformedJoinedWithFailureIsFailure(t *testing.T) {
	g := openTestGate(t, ledgerPath(t), "p1", newClock())
	approve(t, g, payment(100))
	ae, err := g.Authorize(payment(100))
	must(t, err)
	must(t, g.Complete(ae, nil, errors.Join(ErrNotPerformed, errors.New("leg2: HTTP 500 after debit"))))
	if _, err := g.Authorize(payment(100)); !errors.Is(err, ErrEffectFailed) {
		t.Fatalf("joined with failure: want ErrEffectFailed, got %v", err)
	}
}
