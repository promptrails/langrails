# Changelog

## [v1.2.0] - 2026-12-04

### Added

- cache: `WithSemanticCache` wraps a provider with an embedding-similarity
  response cache — a request is answered from an earlier one whose prompt is
  *close in embedding space*, not byte-identical the way `WithCache` requires, so
  "what's the weather in Paris?" and "tell me Paris's weather" share one answer.
  langrails never embeds on its own: the caller supplies an `Embedder`
  (`func(ctx, text) ([]float32, error)` — MemoryRails, a provider embeddings
  endpoint, a local model). Embedding failures are treated as a miss, never a
  request failure. `WithSemanticThreshold`, `WithSemanticMaxEntries` (LRU),
  `WithSemanticTTL` and `WithSemanticText` tune it; `Stream` is passed through
  uncached, as with `WithCache`.
- batch: `BatchProcessor` — submit requests as an asynchronous batch (cheaper,
  higher throughput, at the cost of latency) through one interface:
  `CreateBatch` / `GetBatch` / `BatchResults` / `CancelBatch`, with a
  provider-agnostic `BatchState` (`Terminal()` for polling) and results matched
  to requests by caller-chosen `CustomID`. Implemented on **openai** (encodes
  the requests as a JSONL file, uploads it for the Batch purpose and submits a
  batch over it) and **anthropic** (inline Message Batches — the requests travel
  in the body, no file upload; the `stream` field is stripped, which the Batches
  API rejects). The exact request encoding and response parsing are reused from
  each provider's live path.
- files: `FileStore` — `UploadFile` / `GetFile` / `DownloadFile` / `ListFiles`
  / `DeleteFile` through one interface. Implemented on **openai** (Files API),
  **anthropic** (Files API, beta header sent automatically) and **gemini** (the
  File API's resumable upload; `File.URI` carries the reference to use in a
  message, and download is reported unsupported since Gemini does not serve file
  contents back). Both `FileStore` and `BatchProcessor` are optional capabilities
  a caller reaches by type-asserting a provider, separate from `Provider` because
  not every provider offers them.

## [v1.1.4] - 2026-12-02

### Added

- gemini: Gemini 4 models (`gemini-4-*`) now use the named `thinkingLevel`
  reasoning control, the same path as Gemini 3, instead of the numeric
  `thinkingBudget` they do not honour. `ReasoningMinimal`, which Gemini 4 does
  not support, maps down to the lowest level it accepts (`low`). Gemini 3 and
  2.5 behaviour is unchanged.

## [v1.1.3] - 2026-11-23

### Fixed

- anthropic: streaming now accumulates usage across `message_start` (input and
  cache tokens) and `message_delta` (output tokens) and emits the merged total
  once on `EventDone`. Previously usage was read only from `message_delta`, where
  Anthropic does not repeat the input/cache counts, so streamed Anthropic calls
  reported output tokens only and undercounted cost and budget.
- gemini: streaming usage now includes `CachedTokens` and is emitted even when
  the finish reason is not `STOP` (for example `MAX_TOKENS`), so a truncated
  streamed round is still billed and the cache discount is not lost.

### Added

- streaming: `StreamEvent.FinishReason` carries the provider's own terminal
  reason on `EventDone` (`stop`, `length`/`max_tokens`, `tool_calls`,
  `content_filter`, or a provider-specific value such as Gemini's `MAX_TOKENS` /
  `MALFORMED_FUNCTION_CALL`). `StreamAccumulator.Response` uses it when present,
  falling back to the tool-call-presence heuristic otherwise. This lets a
  consumer distinguish a clean completion from a truncated or filtered one, which
  the heuristic alone cannot. The anthropic, gemini and compat providers set it.

## [v1.1.2] - 2026-11-23

### Fixed

- compat: OpenAI-compatible streams request token usage and preserve the final
  choices-less usage chunk on `EventDone`, so streamed calls have the same
  token and cost accounting as non-streaming calls. Partial compatibility
  endpoints that reject `stream_options` can opt out with
  `compat.WithoutStreamUsage()`.

## [v1.1.0] - 2026-10-30

Everything here is additive; nothing in the v1 API changed. Two fixes
change behavior and are called out under "Fixed".

### Added

- decide: decision models behind one `Decider` interface — Predicate,
  Choice and Score questions answered with per-option probabilities and
  confidence. `decide/openai` speaks OpenAI's Decisions API (GPT Luna),
  `decide/systemone` TypeSafe's System One API (Jev) and compatible
  servers, and `decide.FromProvider` stands in with any chat model
- decide: `Route` is a `Provider` that sends each request to the target
  (provider and model) its answer picks, and `GraphRouter` routes a graph
  edge; both take a minimum confidence and a fallback
- graph: `AddConditionalEdgeCtx` for routers that take the run's context
  and can fail
- graph: `AddNodeWithOptions` with `WithNodeTimeout` (`ErrNodeTimeout`),
  `WithNodeRetry` and `WithErrorHandler`, which can recover the state and
  reroute after the last retry; fan-out branches included
- graph: `Drain` / `WithDrain` stop a run between steps after saving its
  checkpoint (`RunResult.Drained`), for graceful shutdown
- graph: `ResumeValue` reads the resume value without consuming it, so one
  value can answer several questions in a node
- agent: `Edit(args)` decisions let a reviewer change a tool call's
  arguments; `WithToolSchemas` checks edits against the tool's schema
  (`ErrInvalidEdit`) and `ValidateArguments` exposes the check
- agent: `AwaitApproval` pauses a checkpointed graph with a typed
  `ApprovalRequest` instead of blocking, with decisions accumulated in
  `Approvals`
- agent: `Abort(err)` ends a run from a tool; graph interrupts raised in
  tools end it the same way so the graph can pause
- mcp: tool annotations (`Tools`, `ToolNames`, `DestructiveTools`)
- mcp: OAuth 2.1 in `mcp/oauth` — metadata discovery, dynamic client
  registration, authorization code with PKCE (`Loopback` redirect helper),
  resource indicators, refresh and client credentials — plugged in with
  `WithTokenSource`, which retries once after a 401
- mcp: elicitation (`WithElicitation`), with `AwaitElicitation` to pause a
  graph until the user answers
- streaming: `EventToolCallDelta` / `ToolCallDelta` carry tool-call
  arguments as they are generated (OpenAI-compatible, Anthropic, Bedrock,
  OpenAI Responses); agents forward them. Code that treats unknown event
  types as errors should ignore the new type
- openai: `WithResponsesAPI` sends requests to the Responses API, with
  reasoning summaries, encrypted reasoning carried across tool calls, and
  the hosted `web_search` tool. Chat Completions stays the default
- compat: `StrictSchema` exposes the strict structured-output rewrite

### Fixed

- agent: an error from a `HumanInLoop` approver now ends the run, as its
  documentation said; it used to reach the model as the tool result.
  `ToolRetry` no longer retries such errors
- mcp: streamable-HTTP servers that answer with an SSE stream now work;
  the client sends `Accept: application/json, text/event-stream` and
  answers server requests made during a call

## [v1.0.2] - 2026-10-20

Patch release. No API changes.

### Changed

- Go toolchain 1.27.3, for the GO-2026 standard library CVEs
- ci: golangci-lint pinned to v2.14.0

## [v1.0.1] - 2026-10-06

### Added

- retry: `WithRetryableStatuses(statuses ...int)` narrows retries to the
  given HTTP status codes on an `APIError`. The default is unchanged (a rate
  limit or any 5xx), so this is opt-in: pass `WithRetryableStatuses(429, 503)`
  to retry only a transient overload and let a deterministic 500/502 fail fast
  instead of waiting out a backoff for an error that will not clear.

## [v1.0.0] - 2026-09-28

First stable release. From here the API is stable: a breaking change would
need a /v2 module path.

### Breaking

The request types are settled before the freeze (see "Migrating" below):

- `CompletionRequest.OutputSchema` is `json.RawMessage` instead of `*[]byte`
- `CompletionRequest.Thinking` and `ThinkingBudget` are removed in favor of
  `ReasoningEffort` plus the new `ReasoningBudget *int`
- `Message.Role` is a typed `Role` (`RoleSystem`, `RoleUser`, `RoleAssistant`,
  `RoleTool`)

Behavior changes worth knowing:

- compat: strict-mode structured output now applies to every nested object,
  and optional properties become required-but-nullable. Nested schemas used
  to be rejected by OpenAI
- retry: backoff is jittered and capped at one minute by default, and a
  provider's `Retry-After` replaces the backoff; `WithoutJitter` restores
  exact delays
- mcp: a tool result marked `isError` is returned as an error, and multiple
  text blocks are joined instead of keeping only the first

### Added

- tools: typed tools from Go functions (`tools.New`, `tools.Set`), with the
  parameter schema generated from the input struct
- `Generate[T]`: typed structured output, with parse retries and
  `ParseError`
- multimodal: audio and document (PDF) input parts (`AudioPart`,
  `DocumentPart`, `DocumentURLPart`); providers reject parts they cannot
  carry with `ErrUnsupportedContent` before sending
- agent: `Stream` / `StreamMessages` for token-level streaming of the whole
  tool loop
- agent: built-in `ModelCallLimit`, `ToolCallLimit`, `ToolRetry`,
  `ModelFallback`, `ContextEditing` and `ToolSelector` middlewares, plus the
  `ToolWrapper` interface for wrapping tool calls
- graph: durable human-in-the-loop interrupts (`Await`, `WithResumeValue`,
  `RunResult.Interruption`)
- graph: node hooks (`WithHooks`)
- mcp: stdio transport (`NewStdioClient`), resources and prompts; the HTTP
  client echoes `Mcp-Session-Id`, sends `notifications/initialized` and
  follows pagination
- observability: `WithHooks` provider decorator (request, response, error,
  stream events; context-returning for tracing)
- resilience: `WithRateLimit` token bucket, `APIError.RetryAfter` and
  `RetryAfterFromHeader`, `WithMaxDelay`
- caching: `WithCache` response cache with `NewMemoryCache` (LRU + TTL)
- streaming: `StreamAccumulator` and `CollectStream`
- llm: `FromString("provider:model", key)` with API keys from the
  conventional environment variables, `ParseModel`, `MustFromString`

### Docs

- the docs site uses the ai-chat design and no longer reads purple
- new Observability page; stale Perplexity and provider-count references
  removed

### Migrating from v0.10

```go
// OutputSchema
req.OutputSchema = &schema        // before
req.OutputSchema = schema         // after

// Reasoning
req.Thinking = true               // before
req.ReasoningEffort = langrails.ReasoningMedium

req.Thinking, req.ThinkingBudget = true, &n // before
req.ReasoningBudget = &n                     // after (turns reasoning on)

// Role: literals are unchanged; a string variable needs a conversion
msg := langrails.Message{Role: "user"}           // still compiles
msg := langrails.Message{Role: langrails.Role(r)} // r is a string
```

## [v0.10.0] - 2026-09-15

**Breaking: the `llm/perplexity` provider is removed**, along with the
`llm.Perplexity` constant. `llm.New("perplexity", key)` now returns an
unsupported-provider error.

Perplexity retires the chat-completions API this provider spoke on 2026-09-27,
replacing it with an Agent API at `/v1/agent`. After that date the package
reaches no models at all, so it is removed rather than left to fail at run
time. Pin `v0.9.2` if you need it for the remaining days.

The Agent API needs a new provider rather than a changed base URL: it takes an
`input` field and returns a typed `output` array of `message`, `search_results`
and `fetch_url_results` items. It is not written here yet because the published
documentation does not state how a multi-turn conversation is sent, whether
streaming exists, or whether `tools` means function calling or only
Perplexity's own `web_search` — which is both methods of `Provider` plus its
core data structure. It waits for documentation or a verified integration
rather than guesses.

`compat` keeps its Perplexity-style top-level `citations` handling: that is a
wire format other providers use too, not this provider.

## [v0.9.2] - 2026-09-15

- openai: send reasoning effort as the documented top-level `reasoning_effort` string. compat serialized the OpenRouter `{"reasoning":{"effort":...}}` object for every provider, which OpenAI does not read, so the setting was a silent no-op against it
- compat: `Config.ReasoningStyle` picks the wire form; defaults to the object form, so the other 21 compat providers are unchanged
- types: `ReasoningNone` ("none") explicitly turns reasoning OFF, which is distinct from `ReasoningOff` ("" — say nothing and let the provider default). OpenAI's chat/completions refuses function tools on a model that reasons by default unless the effort is explicitly "none"
- anthropic, bedrock, gemini: treat `ReasoningNone` as off rather than as a request to think — these enable thinking on any non-empty effort, and bedrock would have read it as a 10k-token budget

## [v0.9.1] - 2026-09-12

- gemini: map provider-agnostic reasoning effort to Gemini 3 `thinkingLevel`

## [v0.9.0] - 2026-08-27

- gemini: opt-in Vertex AI backend, selected by region, so a deployment whose egress IP Gemini geo-blocks can reach the same models

## [v0.8.6] - 2026-08-23

- build: Go 1.27, golangci-lint v2

## [v0.8.5] - 2026-08-21

- gemini: stop sending a thinking config with 2.5-flash function calling, which returned empty completions

## [v0.8.4] - 2026-08-21

- compat: round-trip tool-call metadata, so a Gemini thoughtSignature survives a turn through an OpenAI-shaped provider

## [v0.8.3] - 2026-08-21

- gemini: drop empty content parts and turns, which Gemini rejects with a 400

## [v0.8.2] - 2026-08-05

- gemini: send structured outputs through `responseJsonSchema` so standard JSON Schema keywords are accepted

## [v0.8.1] - 2026-07-05

- gemini: read/write thoughtSignature at the part level, not inside functionCall

## [v0.8.0] - 2026-06-30

- agent: handle multimodal messages correctly
- graph: enforce the step budget across fan-out branches
- agent: simplify message copy, note redaction/estimate limits
- graph: keep run options per-call instead of mutating the Graph
- docs: cover agents, durable execution and the new graph features in README
- agent: human-in-the-loop approval gate
- agent: regex-based PII redaction middleware
- agent: summarization middleware
- agent: middleware-driven tool-calling loop
- graph: stream step events as nodes complete
- graph: embed a compiled graph as a node (AsNode)
- graph: durable execution via checkpointer + Resume
- graph: add parallel fan-out with a reducer (Send API)
- feat(bedrock): cache tools + system prefixes for multi-turn agents

## [v0.7.3] - 2026-06-25

- feat(anthropic): cache tools + system prefixes for multi-turn agents
- test: cover message/tool-choice conversion in core providers
- test: cover mcp client and tool-loop error paths
- test: cover a2a server paths, server tools, tool choice, streams; expand docs
- test: add perplexity, message, and provider tests; refresh docs

## [v0.7.2] - 2026-06-17

- fix(gemini): textify tool calls without a thoughtSignature

## [v0.7.1] - 2026-06-01

- fix: propagate context cancellation across streaming, fallback, and a2a

## [v0.7.0] - 2026-05-29

- feat(bedrock): add Amazon Bedrock LLM provider via Converse API
- feat(bedrock): prompt caching via cachePoint + cache token usage
- feat(bedrock): wire reasoning (additionalModelRequestFields + reasoningContent)
- feat(gemini): googleSearch grounding citations + cached token usage
- feat(gemini): wire reasoning (thinkingConfig + thought parts + thought tokens)
- feat(anthropic): web search server tool, citations, prompt caching
- feat(anthropic): reasoning via ReasoningEffort + stream thinking deltas
- feat(compat): built-in web search + citation parsing
- feat(compat): surface reasoning content (response + stream)
- feat(compat): wire ToolChoice, JSON mode, ReasoningEffort, cached/reasoning token usage
- feat(vision): wire image content parts into anthropic, gemini, bedrock
- feat(anthropic,gemini,bedrock): wire public ToolChoice
- feat(types): add reasoning, tool-choice, server-tools, citations, cache to domain model
- docs: document reasoning, web search/citations, caching, tool choice, JSON mode, vision
- fix(anthropic): pass web search domain/location filters
- fix(gemini): honor ResponseFormatJSONObject without a schema
- fix(bedrock): use thinking (not reasoning_config) for Converse reasoning
- fix(bedrock): remove unused streamMessageStop type (lint)

## [v0.6.2] - 2026-05-29

- chore: bump Go directive to 1.26.3

## [v0.6.1] - 2026-04-28

- feat(llm): add cerebras, sambanova, hyperbolic, dashscope, huggingface

## [v0.6.0] - 2026-04-28

- feat(llm): add chutes, zai, moonshot, novita, deepinfra, friendli
- docs: fix canonical homepage URL (.com → .ai)

## [v0.5.2] - 2026-04-01

- feat: add Gemini thought_signature support for tool calls

## [v0.5.1] - 2026-04-01

- chore: upgrade Go from 1.24 to 1.26
- ci: restrict test matrix to Go 1.26 (matches go.mod requirement)
- ci: fix Go 1.26 compatibility in CI workflow

## [v0.5.0] - 2026-03-23

- feat: add Perplexity provider (search-augmented LLM)
- docs: add registry usage examples to getting-started and providers pages

## [v0.4.0] - 2026-03-22

- refactor: move providers under llm/ with registry pattern
- docs: add toolkit links to README

## [v0.3.0] - 2026-03-20

- docs: add Ollama to providers page and feature matrix

## [v0.2.0] - 2026-03-20

- feat: add Ollama, vision/multimodal, prompt templates, and memory

## [v0.1.0] - 2026-03-20

- docs: capitalize LangRails in title and heading
- refactor: rename project from llmrails to langrails

## [v0.0.0] - 2026-02-02

Initial project foundation:

- feat: core types, provider interface, and stream events
- feat: OpenAI-compatible base and OpenAI provider
- feat: Anthropic (Claude) provider
- feat: Google Gemini provider
- feat: internal SSE stream reader with tests
- feat: retry and fallback provider decorators with tests
- feat: automatic tool calling loop with executor interface
- feat: sequential prompt chain execution
- feat: LangGraph-style stateful workflow graph engine
- feat: MCP client for tool discovery and execution
- feat: structured output support for Anthropic and Gemini
- feat: A2A (Agent-to-Agent) protocol client and server
- feat: add DeepSeek, Groq, Fireworks, xAI, OpenRouter, Together, Mistral, Cohere providers
- test: compat provider tests with mock HTTP server
- docs: comprehensive documentation for all packages
- chore: add Makefile, golangci-lint config, gosec to CI
- Various fixes and improvements
