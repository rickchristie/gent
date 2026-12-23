package trace

import (
	"errors"
	"time"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/internal/buffer"
)

// Subscribe uses bounded default limits. Use SubscribeWithLimits to read delivery errors.
func (s *Sequencer) Subscribe() (<-chan *Event, func()) {
	sub, err := s.SubscribeWithLimits(gent.DeliveryConfig{})
	if err != nil {
		panic(err)
	}
	return sub.Events(), sub.Close
}

// Subscription reports overflow and timeout independently of execution and checkpoint errors.
type Subscription struct {
	queue *buffer.Delivery[*Event]
	close func()
}

// Events returns owned display events in sequence order until delivery stops.
func (s *Subscription) Events() <-chan *Event { return s.queue.Receive() }

// Err returns the delivery failure, or nil for normal closure. Read it after Done closes.
func (s *Subscription) Err() error { return s.queue.Err() }

// Done closes after the delivery worker has stopped and released its queued data.
func (s *Subscription) Done() <-chan struct{} { return s.queue.Done() }

// Close discards pending delivery and waits for its worker. Repeated calls are safe.
func (s *Subscription) Close() { s.close() }

// SubscribeWithLimits bounds both event count and JSON bytes. A slow consumer is disconnected;
// the application must reload saved state after Err reports a delivery failure.
func (s *Sequencer) SubscribeWithLimits(cfg gent.DeliveryConfig) (*Subscription, error) {
	if cfg.MaxEvents < 0 || cfg.MaxBytes < 0 || cfg.Timeout < 0 {
		return nil, errors.New("trace: delivery limits must not be negative")
	}
	if cfg.MaxEvents == 0 {
		cfg.MaxEvents = 4096
	}
	if cfg.MaxBytes == 0 {
		cfg.MaxBytes = 8 * 1024 * 1024
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = 30 * time.Second
	}
	queue := buffer.NewDelivery[*Event](cfg.MaxEvents, cfg.MaxBytes, cfg.Timeout)
	s.mu.Lock()
	if s.closed {
		queue.Close()
	} else {
		s.liveSubscribers[queue] = struct{}{}
	}
	s.mu.Unlock()
	remove := func() { s.mu.Lock(); delete(s.liveSubscribers, queue); s.mu.Unlock() }
	go func() { <-queue.Done(); remove() }()
	return &Subscription{queue: queue, close: func() {
		remove()
		queue.Discard()
		<-queue.Done()
	}}, nil
}
