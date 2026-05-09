package calendar

import (
	"testing"
	"time"
)

func TestListServices(t *testing.T) {
	c := NewMock()
	svcs := c.ListServices()
	if len(svcs) != 4 {
		t.Fatalf("got %d services, want 4", len(svcs))
	}
}

func TestListStylists(t *testing.T) {
	c := NewMock()
	if got := c.ListStylists(); len(got) != 3 {
		t.Fatalf("got %d stylists, want 3", len(got))
	}
}

func TestCheckAvailability(t *testing.T) {
	c := NewMock()
	day := time.Date(2026, 5, 12, 0, 0, 0, 0, time.UTC) // Tuesday
	slots, err := c.CheckAvailability("haircut", "Maya", day)
	if err != nil {
		t.Fatal(err)
	}
	if len(slots) == 0 {
		t.Fatal("no slots returned for a normal Tuesday")
	}
}

func TestBookAndConflict(t *testing.T) {
	c := NewMock()
	when := time.Date(2026, 5, 12, 15, 0, 0, 0, time.UTC)
	id, err := c.Book("haircut", "Maya", when, "Tarun", "+15551234567")
	if err != nil {
		t.Fatal(err)
	}
	if id == "" {
		t.Fatal("empty appointment id")
	}
	if _, err := c.Book("haircut", "Maya", when, "Other", "+15550000000"); err == nil {
		t.Fatal("expected conflict, got nil")
	}
}

func TestRescheduleAndCancel(t *testing.T) {
	c := NewMock()
	t1 := time.Date(2026, 5, 12, 15, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 5, 12, 16, 30, 0, 0, time.UTC)
	id, _ := c.Book("haircut", "Maya", t1, "Tarun", "+15551234567")
	if err := c.Reschedule(id, t2); err != nil {
		t.Fatalf("reschedule: %v", err)
	}
	if err := c.Cancel(id); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if err := c.Cancel(id); err == nil {
		t.Fatal("cancel of cancelled appt should error")
	}
}

func TestUnknownStylist(t *testing.T) {
	c := NewMock()
	when := time.Date(2026, 5, 12, 15, 0, 0, 0, time.UTC)
	if _, err := c.Book("haircut", "NoOne", when, "x", "+1"); err == nil {
		t.Fatal("expected unknown-stylist error")
	}
}
