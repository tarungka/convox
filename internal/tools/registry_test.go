package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/tarungopal/livetalk/internal/calendar"
)

func TestDefinitions(t *testing.T) {
	r := New(calendar.NewMock())
	defs := r.Definitions()
	wantNames := []string{"list_services", "check_availability", "book_appointment", "reschedule_appointment", "cancel_appointment"}
	for _, w := range wantNames {
		found := false
		for _, d := range defs {
			if d.Name == w {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("missing tool %s", w)
		}
	}
}

func TestDispatchListServices(t *testing.T) {
	r := New(calendar.NewMock())
	out, err := r.Dispatch(context.Background(), "list_services", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "haircut") {
		t.Errorf("expected haircut in output, got: %s", out)
	}
}

func TestDispatchBook(t *testing.T) {
	r := New(calendar.NewMock())
	args := json.RawMessage(`{"service":"haircut","stylist":"Maya","datetime":"2026-05-12T15:00:00Z","customer_name":"Tarun","customer_phone":"+15551234567"}`)
	out, err := r.Dispatch(context.Background(), "book_appointment", args)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "appt_") {
		t.Errorf("expected appointment id in output, got: %s", out)
	}
}

func TestDispatchUnknownTool(t *testing.T) {
	r := New(calendar.NewMock())
	if _, err := r.Dispatch(context.Background(), "nope", json.RawMessage(`{}`)); err == nil {
		t.Fatal("expected error for unknown tool")
	}
}
