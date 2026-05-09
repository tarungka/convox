// Package turn owns the conversational state machine: when has the caller
// finished speaking, when has the caller interrupted the agent.
package turn

import "time"

type State int

const (
	Listening State = iota
	CallerSpeaking
	CallerEnded
	AgentSpeaking
)

type EventKind int

const (
	TurnReady EventKind = iota
	BargeIn
)

type Event struct {
	Kind EventKind
	Text string
}

type VadEventKind int

const (
	SpeechStart VadEventKind = iota
	SpeechEnd
)

type VadEvent struct {
	Kind VadEventKind
	Time uint64
}

type SttEvent struct {
	Final bool
	Text  string
	Time  uint64
}

type Config struct {
	BargeInConfirmMs int
}

type Manager struct {
	cfg   Config
	in    chan any
	out   chan Event
	stop  chan struct{}
	state State
}

func NewManager(c Config) *Manager {
	if c.BargeInConfirmMs == 0 {
		c.BargeInConfirmMs = 150
	}
	return &Manager{
		cfg:   c,
		in:    make(chan any, 32),
		out:   make(chan Event, 8),
		stop:  make(chan struct{}),
		state: Listening,
	}
}

func (m *Manager) Events() <-chan Event       { return m.out }
func (m *Manager) OnVad(e VadEvent)            { m.in <- e }
func (m *Manager) OnStt(e SttEvent)            { m.in <- e }
func (m *Manager) AgentStartedSpeaking()       { m.in <- agentSpeaking{} }
func (m *Manager) AgentFinishedSpeaking()      { m.in <- agentDone{} }
func (m *Manager) Stop()                        { close(m.stop) }

type agentSpeaking struct{}
type agentDone struct{}

func (m *Manager) Run() {
	var confirmTimer <-chan time.Time
	for {
		select {
		case <-m.stop:
			return
		case msg := <-m.in:
			switch e := msg.(type) {
			case VadEvent:
				confirmTimer = m.handleVad(e, confirmTimer)
			case SttEvent:
				m.handleStt(e)
			case agentSpeaking:
				m.state = AgentSpeaking
			case agentDone:
				if m.state == AgentSpeaking {
					m.state = Listening
				}
			}
		case <-confirmTimer:
			confirmTimer = nil
			if m.state == AgentSpeaking {
				m.state = CallerSpeaking
				m.out <- Event{Kind: BargeIn}
			}
		}
	}
}

func (m *Manager) handleVad(e VadEvent, timer <-chan time.Time) <-chan time.Time {
	switch e.Kind {
	case SpeechStart:
		switch m.state {
		case Listening:
			m.state = CallerSpeaking
		case AgentSpeaking:
			return time.After(time.Duration(m.cfg.BargeInConfirmMs) * time.Millisecond)
		}
	case SpeechEnd:
		switch m.state {
		case CallerSpeaking:
			m.state = CallerEnded
		case AgentSpeaking:
			return nil
		}
	}
	return timer
}

func (m *Manager) handleStt(e SttEvent) {
	if !e.Final {
		return
	}
	if m.state == CallerEnded {
		m.out <- Event{Kind: TurnReady, Text: e.Text}
		m.state = Listening
	}
}
