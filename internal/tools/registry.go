// Package tools wires calendar operations as OpenAI function-calling tools.
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/tarungopal/livetalk/internal/calendar"
)

// Definition is a JSON-schema function description, matched to OpenAI's
// chat-completions tool format. We emit it in OpenAI's expected shape from
// openaiclient.
type Definition struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type Registry struct {
	cal *calendar.Mock
}

func New(c *calendar.Mock) *Registry { return &Registry{cal: c} }

func (r *Registry) Definitions() []Definition {
	return []Definition{
		{
			Name:        "list_services",
			Description: "List the services the salon offers (name, duration, price).",
			Parameters:  json.RawMessage(`{"type":"object","properties":{},"required":[]}`),
		},
		{
			Name:        "check_availability",
			Description: "Find open slots for a given service, stylist, and date.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"service":{"type":"string"},"stylist":{"type":"string"},"date":{"type":"string","description":"ISO-8601 date YYYY-MM-DD"}},"required":["service","stylist","date"]}`),
		},
		{
			Name:        "book_appointment",
			Description: "Book an appointment. Returns appointment id on success.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"service":{"type":"string"},"stylist":{"type":"string"},"datetime":{"type":"string","description":"ISO-8601"},"customer_name":{"type":"string"},"customer_phone":{"type":"string"}},"required":["service","stylist","datetime","customer_name","customer_phone"]}`),
		},
		{
			Name:        "reschedule_appointment",
			Description: "Move an existing appointment to a new datetime.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"appointment_id":{"type":"string"},"new_datetime":{"type":"string"}},"required":["appointment_id","new_datetime"]}`),
		},
		{
			Name:        "cancel_appointment",
			Description: "Cancel an appointment.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"appointment_id":{"type":"string"}},"required":["appointment_id"]}`),
		},
	}
}

// Dispatch executes a tool call and returns a JSON string suitable for
// feeding back to the LLM as the tool result.
func (r *Registry) Dispatch(ctx context.Context, name string, args json.RawMessage) (string, error) {
	switch name {
	case "list_services":
		return marshal(r.cal.ListServices())
	case "check_availability":
		var p struct {
			Service string `json:"service"`
			Stylist string `json:"stylist"`
			Date    string `json:"date"`
		}
		if err := json.Unmarshal(args, &p); err != nil {
			return "", err
		}
		day, err := time.Parse("2006-01-02", p.Date)
		if err != nil {
			return "", fmt.Errorf("bad date: %w", err)
		}
		slots, err := r.cal.CheckAvailability(p.Service, p.Stylist, day)
		if err != nil {
			return errResult(err), nil
		}
		strs := make([]string, len(slots))
		for i, s := range slots {
			strs[i] = s.Format(time.RFC3339)
		}
		return marshal(map[string]any{"slots": strs})
	case "book_appointment":
		var p struct {
			Service       string `json:"service"`
			Stylist       string `json:"stylist"`
			Datetime      string `json:"datetime"`
			CustomerName  string `json:"customer_name"`
			CustomerPhone string `json:"customer_phone"`
		}
		if err := json.Unmarshal(args, &p); err != nil {
			return "", err
		}
		when, err := time.Parse(time.RFC3339, p.Datetime)
		if err != nil {
			return "", fmt.Errorf("bad datetime: %w", err)
		}
		id, err := r.cal.Book(p.Service, p.Stylist, when, p.CustomerName, p.CustomerPhone)
		if err != nil {
			return errResult(err), nil
		}
		return marshal(map[string]any{"appointment_id": id})
	case "reschedule_appointment":
		var p struct {
			AppointmentId string `json:"appointment_id"`
			NewDatetime   string `json:"new_datetime"`
		}
		if err := json.Unmarshal(args, &p); err != nil {
			return "", err
		}
		when, err := time.Parse(time.RFC3339, p.NewDatetime)
		if err != nil {
			return "", fmt.Errorf("bad datetime: %w", err)
		}
		if err := r.cal.Reschedule(p.AppointmentId, when); err != nil {
			return errResult(err), nil
		}
		return marshal(map[string]any{"ok": true})
	case "cancel_appointment":
		var p struct {
			AppointmentId string `json:"appointment_id"`
		}
		if err := json.Unmarshal(args, &p); err != nil {
			return "", err
		}
		if err := r.cal.Cancel(p.AppointmentId); err != nil {
			return errResult(err), nil
		}
		return marshal(map[string]any{"ok": true})
	default:
		return "", fmt.Errorf("unknown tool %q", name)
	}
}

func marshal(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}

func errResult(err error) string {
	b, _ := json.Marshal(map[string]string{"error": err.Error()})
	return string(b)
}
