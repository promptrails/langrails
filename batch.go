package langrails

import (
	"context"
	"time"
)

// BatchState is where a batch is in its lifecycle. Providers use different
// wire values (OpenAI "validating"/"in_progress"/"completed", Anthropic
// "in_progress"/"ended"); LangRails maps them to the states below so a caller
// can poll without knowing which provider ran it.
type BatchState string

const (
	// BatchValidating means the batch is being checked before it runs.
	BatchValidating BatchState = "validating"

	// BatchInProgress means the provider is working through the requests.
	BatchInProgress BatchState = "in_progress"

	// BatchFinalizing means the requests are done and results are being
	// prepared.
	BatchFinalizing BatchState = "finalizing"

	// BatchCompleted means the batch finished and results are available.
	BatchCompleted BatchState = "completed"

	// BatchFailed means the batch failed as a whole.
	BatchFailed BatchState = "failed"

	// BatchCancelled means the batch was cancelled.
	BatchCancelled BatchState = "cancelled"

	// BatchExpired means the batch did not finish inside the provider's
	// completion window.
	BatchExpired BatchState = "expired"
)

// Terminal reports whether no further polling will change the state.
func (s BatchState) Terminal() bool {
	switch s {
	case BatchCompleted, BatchFailed, BatchCancelled, BatchExpired:
		return true
	default:
		return false
	}
}

// BatchRequest is one request in a batch, tagged with a caller-chosen CustomID
// that the matching [BatchResult] carries back. CustomIDs must be unique within
// a batch.
type BatchRequest struct {
	CustomID string
	Request  *CompletionRequest
}

// Batch is a submitted batch and its progress counts.
type Batch struct {
	// ID is the provider's handle for the batch.
	ID string

	// State is the batch's lifecycle state.
	State BatchState

	// Total, Completed and Failed count the requests in the batch; a
	// provider that does not report a count leaves it 0.
	Total     int
	Completed int
	Failed    int

	// CreatedAt is when the batch was submitted, when reported.
	CreatedAt time.Time
}

// BatchResult is one request's outcome, matched to its request by CustomID.
// Exactly one of Response and Error is set.
type BatchResult struct {
	CustomID string
	Response *CompletionResponse
	Error    error
}

// BatchProcessor is a provider that runs requests as an asynchronous batch —
// cheaper and higher-throughput than live calls, at the cost of latency. The
// provider packages that support it implement it on their Provider;
// type-assert to reach it:
//
//	if bp, ok := any(provider).(langrails.BatchProcessor); ok {
//	    b, err := bp.CreateBatch(ctx, reqs)
//	    // poll GetBatch until b.State.Terminal(), then BatchResults(ctx, b.ID)
//	}
//
// It is separate from [Provider] because not every provider offers batching.
type BatchProcessor interface {
	// CreateBatch submits the requests and returns the batch, which starts
	// non-terminal. Results are fetched later with BatchResults.
	CreateBatch(ctx context.Context, requests []BatchRequest) (*Batch, error)

	// GetBatch returns the batch's current state and counts.
	GetBatch(ctx context.Context, id string) (*Batch, error)

	// BatchResults returns the results of a completed batch, one per request,
	// matched by CustomID. Order is not guaranteed.
	BatchResults(ctx context.Context, id string) ([]BatchResult, error)

	// CancelBatch requests cancellation of a batch still in progress.
	CancelBatch(ctx context.Context, id string) error
}
