package domain

import "testing"

func TestOrderTransitions(t *testing.T) {
	o := &Order{Status: StatusPendingPayment}

	if err := o.TransitionTo(StatusShipped); err != ErrInvalidStateTransition {
		t.Fatalf("expected ErrInvalidStateTransition, got %v", err)
	}
	if err := o.TransitionTo(StatusPaymentConfirmed); err != nil {
		t.Fatalf("unexpected error confirming payment: %v", err)
	}
	if err := o.TransitionTo(StatusProcessing); err != nil {
		t.Fatalf("unexpected error moving to processing: %v", err)
	}
	if !o.CanCancel() {
		t.Fatal("expected processing order to be cancellable")
	}
	if err := o.TransitionTo(StatusShipped); err != nil {
		t.Fatalf("unexpected error shipping order: %v", err)
	}
	if o.CanCancel() {
		t.Fatal("shipped order should not be cancellable")
	}
	if err := o.TransitionTo(StatusCancelled); err != ErrOrderAlreadyProcessed {
		t.Fatalf("expected ErrOrderAlreadyProcessed, got %v", err)
	}
	if err := o.TransitionTo(StatusDelivered); err != nil {
		t.Fatalf("unexpected error delivering order: %v", err)
	}
	if err := o.TransitionTo(StatusRefunded); err != nil {
		t.Fatalf("unexpected error refunding delivered order: %v", err)
	}
}
