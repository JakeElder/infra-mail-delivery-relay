package webhook

import "context"

type BrokerOutcome string

const (
	BrokerForwarded BrokerOutcome = "forwarded"
	BrokerIgnored   BrokerOutcome = "ignored"
	BrokerRejected  BrokerOutcome = "rejected"
	BrokerFailed    BrokerOutcome = "failed"
)

type BrokerResult struct {
	Target   string
	Outcome  BrokerOutcome
	Reason   string
	Cause    string
	Attempts int
	Status   int
}

// Broker forwards one normalized occurrence without owning provider HTTP responses or logs.
type Broker interface {
	Forward(ctx context.Context, event EmailEvent) BrokerResult
}
