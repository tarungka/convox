// Package calendar provides an in-memory salon scheduling backend.
package calendar

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"
)

type Service struct {
	Name        string
	DurationMin int
	PriceUSD    int
}

type Stylist struct {
	Name     string
	Services []string
}

type Appointment struct {
	ID        string
	Service   string
	Stylist   string
	Start     time.Time
	End       time.Time
	CustName  string
	CustPhone string
	Cancelled bool
}

type Mock struct {
	mu           sync.Mutex
	services     map[string]Service
	stylists     map[string]Stylist
	appointments map[string]*Appointment
}

func NewMock() *Mock {
	return &Mock{
		services: map[string]Service{
			"haircut": {"haircut", 30, 45},
			"color":   {"color", 90, 120},
			"blowout": {"blowout", 30, 35},
			"beard":   {"beard", 15, 20},
		},
		stylists: map[string]Stylist{
			"Maya":   {"Maya", []string{"haircut", "color", "blowout"}},
			"Jordan": {"Jordan", []string{"haircut", "color", "blowout"}},
			"Sam":    {"Sam", []string{"haircut", "beard"}},
		},
		appointments: map[string]*Appointment{},
	}
}

func (m *Mock) ListServices() []Service {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Service, 0, len(m.services))
	for _, s := range m.services {
		out = append(out, s)
	}
	return out
}

func (m *Mock) ListStylists() []Stylist {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Stylist, 0, len(m.stylists))
	for _, s := range m.stylists {
		out = append(out, s)
	}
	return out
}

// CheckAvailability returns 30-min-aligned start times the stylist is free for
// the requested service on the given day (9am-5pm working hours).
func (m *Mock) CheckAvailability(service, stylist string, day time.Time) ([]time.Time, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	svc, ok := m.services[service]
	if !ok {
		return nil, fmt.Errorf("unknown service %q", service)
	}
	st, ok := m.stylists[stylist]
	if !ok {
		return nil, fmt.Errorf("unknown stylist %q", stylist)
	}
	if !contains(st.Services, service) {
		return nil, fmt.Errorf("%s does not offer %s", stylist, service)
	}
	day = time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, day.Location())
	var slots []time.Time
	for h := 9; h < 17; h++ {
		for min := 0; min < 60; min += 30 {
			start := day.Add(time.Duration(h)*time.Hour + time.Duration(min)*time.Minute)
			end := start.Add(time.Duration(svc.DurationMin) * time.Minute)
			if end.Hour() > 17 || (end.Hour() == 17 && end.Minute() > 0) {
				continue
			}
			if !m.hasConflict(stylist, start, end) {
				slots = append(slots, start)
			}
		}
	}
	return slots, nil
}

func (m *Mock) Book(service, stylist string, start time.Time, name, phone string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	svc, ok := m.services[service]
	if !ok {
		return "", fmt.Errorf("unknown service %q", service)
	}
	if _, ok := m.stylists[stylist]; !ok {
		return "", fmt.Errorf("unknown stylist %q", stylist)
	}
	end := start.Add(time.Duration(svc.DurationMin) * time.Minute)
	if m.hasConflict(stylist, start, end) {
		return "", errors.New("slot unavailable")
	}
	id := newID()
	m.appointments[id] = &Appointment{
		ID: id, Service: service, Stylist: stylist,
		Start: start, End: end, CustName: name, CustPhone: phone,
	}
	return id, nil
}

func (m *Mock) Reschedule(id string, newStart time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.appointments[id]
	if !ok || a.Cancelled {
		return errors.New("appointment not found")
	}
	dur := a.End.Sub(a.Start)
	newEnd := newStart.Add(dur)
	for oid, other := range m.appointments {
		if oid == id || other.Cancelled {
			continue
		}
		if other.Stylist == a.Stylist && overlaps(newStart, newEnd, other.Start, other.End) {
			return errors.New("new slot conflicts")
		}
	}
	a.Start, a.End = newStart, newEnd
	return nil
}

func (m *Mock) Cancel(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.appointments[id]
	if !ok || a.Cancelled {
		return errors.New("appointment not found")
	}
	a.Cancelled = true
	return nil
}

func (m *Mock) Get(id string) (*Appointment, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.appointments[id]
	return a, ok && !a.Cancelled
}

func (m *Mock) hasConflict(stylist string, start, end time.Time) bool {
	for _, a := range m.appointments {
		if a.Cancelled || a.Stylist != stylist {
			continue
		}
		if overlaps(start, end, a.Start, a.End) {
			return true
		}
	}
	return false
}

func overlaps(a1, a2, b1, b2 time.Time) bool {
	return a1.Before(b2) && b1.Before(a2)
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

func newID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return "appt_" + hex.EncodeToString(b)
}
