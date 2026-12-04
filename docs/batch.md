# Batch

Batch processing runs many requests asynchronously — cheaper and higher
throughput than live calls, at the cost of latency (providers allow up to 24h).
langrails exposes it through one optional capability interface,
`BatchProcessor`:

```go
type BatchProcessor interface {
    CreateBatch(ctx context.Context, requests []BatchRequest) (*Batch, error)
    GetBatch(ctx context.Context, id string) (*Batch, error)
    BatchResults(ctx context.Context, id string) ([]BatchResult, error)
    CancelBatch(ctx context.Context, id string) error
}
```

It is separate from `Provider` because not every provider offers batching. A
provider that does implements it on its concrete type; reach it with a type
assertion.

## Submitting and polling

Each request carries a caller-chosen `CustomID` that the matching result carries
back (they must be unique within a batch):

```go
provider := openai.New("sk-...")
bp := any(provider).(langrails.BatchProcessor)

batch, err := bp.CreateBatch(ctx, []langrails.BatchRequest{
    {CustomID: "a", Request: &langrails.CompletionRequest{Model: "gpt-4o", Messages: msgsA}},
    {CustomID: "b", Request: &langrails.CompletionRequest{Model: "gpt-4o", Messages: msgsB}},
})

// poll until terminal
for {
    batch, err = bp.GetBatch(ctx, batch.ID)
    if err != nil || batch.State.Terminal() {
        break
    }
    time.Sleep(30 * time.Second)
}

results, err := bp.BatchResults(ctx, batch.ID)
for _, r := range results {
    if r.Error != nil {
        // this request failed
        continue
    }
    fmt.Println(r.CustomID, r.Response.Content)
}
```

## State

`BatchState` is provider-agnostic — providers use different wire values and
langrails maps them to the same set:

```
BatchValidating  BatchInProgress  BatchFinalizing
BatchCompleted   BatchFailed      BatchCancelled   BatchExpired
```

`State.Terminal()` reports whether further polling will change anything
(completed, failed, cancelled or expired). `Batch` also carries `Total`,
`Completed` and `Failed` counts where the provider reports them.

## Results

`BatchResults` returns one `BatchResult` per request, matched by `CustomID`
(order is not guaranteed); exactly one of `Response` and `Error` is set:

```go
type BatchResult struct {
    CustomID string
    Response *CompletionResponse
    Error    error
}
```

The request encoding and response parsing are the provider's own live-path
code reused, so a batched response is identical to the one the same request
would return live.

## Provider support

| Provider | Mechanism | Notes |
|----------|-----------|-------|
| OpenAI | file-backed | the requests are encoded as a JSONL file, uploaded for the `batch` purpose (see [Files](files.md)) and submitted as a batch; requires the Chat Completions API, not the Responses API |
| Anthropic | inline | the requests travel in the request body — no file upload; the `stream` field is stripped, which the Message Batches API rejects |
