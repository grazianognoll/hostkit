package alerting

import (
	"context"
	"sync"
	"time"
)

type Condition struct {
	Name     string `json:"name"`
	Resource string `json:"resource,omitempty"`
}

type Event struct {
	Condition
	At       time.Time `json:"at"`
	Delivery string    `json:"delivery"`
}

type Notifier struct {
	state    StateStore
	mu       sync.Mutex
	cooldown time.Duration
	send     func(context.Context, Event) error
	active   map[Condition]time.Time
	recent   []Event
}

func New(cooldown time.Duration, send func(context.Context, Event) error) *Notifier {
	return &Notifier{cooldown: cooldown, send: send, active: make(map[Condition]time.Time)}
}

// Evaluate is called by the polling loop with its complete set of firing
// conditions. A recovered condition can notify immediately if it recurs.
func (n *Notifier) Evaluate(ctx context.Context, now time.Time, firing []Condition) {
	n.Observe(ctx, now, firing, true)
}

// Observe keeps existing cooldowns when a polling cycle has incomplete data.
func (n *Notifier) Observe(ctx context.Context, now time.Time, firing []Condition, complete bool) {

	if n.state != nil {
		n.evaluatePersisted(ctx, now, firing, complete)
		return
	}
	n.mu.Lock()
	next := make(map[Condition]time.Time, len(firing))
	var events []Event
	for _, condition := range firing {
		if _, seen := next[condition]; seen {
			continue
		}
		at, seen := n.active[condition]
		if !seen || now.Sub(at) >= n.cooldown {
			at = now
			events = append(events, Event{Condition: condition, At: now, Delivery: "local"})
		}
		next[condition] = at
	}
	if !complete {
		for condition, at := range n.active {
			if _, ok := next[condition]; !ok {
				next[condition] = at
			}
		}
	}
	n.active = next
	n.mu.Unlock()
	for _, event := range events {
		if n.send != nil {
			event.Delivery = "sent"
			if n.send(ctx, event) != nil {
				event.Delivery = "failed"
				// Retry on the next poll if this delivery failed.
				n.mu.Lock()
				if n.active[event.Condition].Equal(now) {
					delete(n.active, event.Condition)
				}
				n.mu.Unlock()
			}
		}
		n.mu.Lock()
		if len(n.recent) == 100 {
			copy(n.recent, n.recent[1:])
			n.recent = n.recent[:99]
		}
		n.recent = append(n.recent, event)
		n.mu.Unlock()
	}
}

func (n *Notifier) Recent() []Event {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := make([]Event, len(n.recent))
	for i, event := range n.recent {
		out[len(out)-1-i] = event
	}
	return out
}
