# Integration scenarios

Use the [streaming chat server](../examples/chat/README.md) to run the airline and e-commerce
scenarios interactively:

```sh
cd examples/chat
go run .
```

Select a provider from the credentials in the project `.env`. The browser shows model progress,
tool calls, accepted answers, and saved evidence. The chat list lets you return to an earlier
conversation. Server Reset clears conversations and their simulated service data.

The server uses the shared `NewChatConfig` functions in [airline](airline/chat.go) and
[ecommerce](ecommerce/chat.go). They supply the original tasks, prompts, rules, policy suggestions,
tools, and fixtures. The additional investigation tasks use the same data. The interactive terminal
menu and its conversation wrapper were removed to keep one interactive integration interface.
The separate model streaming menu was also removed. Its Go scenarios remain in
`models/streaming_test.go`, and their helpers now compile only for tests. The `gent` setup and
model-management commands remain available.

## Automated coverage

The existing Go tests still cover the scenario variants: native tools, SearchChain, policy
suggestions, compaction, and programmatic tool calling. They also keep provider request-mapping
checks and fixture assertions. Removing the terminal menu does not remove this coverage.

Automated scenarios add any policy suggestion once, after the customer's message in the
task. This keeps the guidance in the same position in later requests, including summaries.
Moving it on each call would change the prefix that Claude checks for signed thinking.

```sh
go test ./integrationtest/... -count=1 -timeout 300s
go -C examples/chat test ./... -count=1 -timeout 300s
node examples/chat/tests/browser.mjs
```

Without configured provider keys, live Go tests skip their paid calls. Fixture and browser demo
tests still run. The server module tests both tasks through HTTP/SSE for each eligible provider.
It verifies tool work, progress, accepted output, and equivalent replay
from complete batches or a RunStateSnapshot plus its accepted tail.

Use the release environment helper to load one provider without executing `.env` as shell code:

```sh
go -C scripts build -o /tmp/gent-envrun ./envrun
/tmp/gent-envrun -env-file .env -provider OpenAI -- \
  go -C examples/chat test -run '^TestLiveChatScenarios$/^openai$/^airline$' -count=1 -timeout 300s
```

Use `ecommerce` for the other task. The live provider names are `OpenAI`, `Anthropic`, and `xAI`.
The Go subtest names are lowercase. Live policy search uses the ONNX setup and
`multilingual-e5-small` model described in the chat README.

Run `go -C examples/chat test -run '^TestGeminiChatScenarios$' -count=1` for the same two tasks
with a local Gemini service. The model tests also cover Vertex AI with local fixtures. Google
credentials do not select paid tests. See the
[Google provider test policy](../development/releasing.md#google-provider-test-policy).

`testutil.AvailableModels` retains the model configurations used by the automated scenario and
request tests. Change its settings with the associated request tests. The chat server has its own
small default model selection in `examples/chat/providers.go`; `_MODEL` settings can override it.
See [native model adapters](../docs/content/agent/models.md) for continuation behavior.
