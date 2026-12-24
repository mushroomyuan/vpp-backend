package worker

import "time"

type CommandOutboxMetrics interface {
	Claimed(n int)
	Published(n int)
	Dropped(n int)
	Failed(n int)
	SetBacklog(pending int64, oldestAge time.Duration)
}

type noopCommandOutboxMetrics struct{}

func (noopCommandOutboxMetrics) Claimed(int)                     {}
func (noopCommandOutboxMetrics) Published(int)                   {}
func (noopCommandOutboxMetrics) Dropped(int)                     {}
func (noopCommandOutboxMetrics) Failed(int)                      {}
func (noopCommandOutboxMetrics) SetBacklog(int64, time.Duration) {}
