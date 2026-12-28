# Release Gent

Release from a clean `main` commit that is already pushed. Keep the branch linear. Get the owner's
permission to commit, push, and publish before those actions.

```sh
# Preview only. This command does not change Git state or call providers.
bash scripts/release.sh v0.8.0 --notes /tmp/gent-release-notes.md

# Verify, tag, check the published packages, then create the GitHub release.
bash scripts/release.sh v0.8.0 --notes /tmp/gent-release-notes.md --execute
```

Choose the next version from the current tags. Public API changes can require a new minor version
while Gent remains below v1. Supply release notes that describe the new behavior and API changes.
There is no default version and no option to bypass checks during publication.

## Package boundaries

Docs and examples remain in the Git repository. They are not part of the Go module ZIP or GitHub
source archive. Root README and license files stay in the library package.

Two rules are necessary. `.gitattributes` applies `export-ignore` to `docs/` and `examples/` for Git
source archives. Separate `go.mod` files at those roots exclude the same trees from Go module ZIPs.
The chat application also has its own module. Release tools have a separate `scripts` module so
their dependencies do not enter the library module. Local `replace` directives point to the root.

Do not use `.gitattributes` alone to control the Go download. Do not move example assets into a
library package or remove their module boundaries. A root `go.work` is not necessary.

```sh
go -C scripts run ./releasecheck -root .. -out /tmp/gent-module.zip
```

This command passes the current tracked and non-ignored files to Go's module ZIP writer. It checks
that the input includes the teaching files and that the output excludes them. It also checks a real
Git archive with current attributes. No staging or commit is necessary. Publication checks the
GitHub source archive and the downloaded module too, so a local build cannot hide a packaging fault.

## Release checks

```sh
# Run the same checks for the candidate, using its model review.
bash scripts/verify-release.sh v0.13.0
```

The gate runs native, CGO-disabled, and race suites in all five modules. It checks documentation
examples, site builds, npm advisories, browsers, package contents, and the CLI. Install Node
20.19.0 or later and Chromium. Set `CHROMIUM_PATH` for docs and `CHROME_PATH` for chat to select
a Chromium executable. Set `RELEASE_REPORT_DIR` to choose the log folder.

The root suites read the fixed persistence corpus in
[`internal/multiturntest/testdata/storage`](../internal/multiturntest/testdata/storage/README.md).
The [storage baseline](../req-multi-turn.md#storage-reset-to-v6) is v6 with run schema 9.
Check the fixed v6 runs and rejection of older formats on every root. Keep all supported
representations from this baseline. Add files for each new representation or run schema.
Verify old receipts, archive content, and continuation with the current writer before release.
An encoder and decoder built from the same revision cannot establish upgrade compatibility alone.

Go test modes run in sequence with one package at a time. Concurrent modes can make the large
recovery suites exceed their 300-second package deadline through CPU contention. The gate keeps
that deadline and all scenarios, collects each module's result, then reports failures. Each mode
has its own process environment so CGO-disabled settings cannot enter the race suite.

The gate reads `.env` as data and honors existing environment settings. It does not execute shell
expressions or print credentials. Fixture suites receive no live-provider settings. Each configured
provider in the live test scope then runs against its real endpoint. These calls use tokens or
credits. xAI also runs the pinned streaming checks and the airline and e-commerce scenarios.

Each live feature has its own 300-second test deadline. One shared package deadline can expire
before later features get their full request allowance. This does not change their assertions or
the shorter request and scenario timeouts.

### Google provider test policy

Since November 30, 2026, automated Gent tests use local fixtures for both the Gemini Developer API
and Vertex AI. This applies to development, CI, release checks, chat scenarios, and browser tests.
Personal credentials, a project in Application Default Credentials, and require-all mode do not
enable Google live tests. Report both providers as **fixture-tested** in release evidence.

On November 26, 2026, Google notified the maintainer that it had suspended Gent's Cloud project.
Gent used the models to test its open-source Go agent library. The notice cited a
suspected violation of the AI/ML use restrictions in Section 17. That section covers competitive
use, model substitution or improvement using Google's output, and reverse engineering. The notice
did not identify a subsection, request, model, or specific action. The maintainer submitted an
appeal. Neither the short bursts during release testing nor an earlier image refusal establish
what triggered the suspension. [Google Cloud Service Specific Terms][google-terms]

Vertex AI used a project endpoint and OAuth credentials. A later Vertex test failed while obtaining
an access token, before sending a model prompt. The Gemini Developer API used an API key and a
different endpoint. Its tests still received responses. An API key belongs to a Cloud project.
Those responses do not identify the key's project, explain how Google applied the suspension, or
establish permission to continue testing. The maintainer uses a personal Google account and chose
to stop all Google model traffic from automated tests. Do not switch keys, projects, or gateways
to run these checks. A change to this policy needs a new maintainer decision.
[Gemini API keys and projects][google-keys]

The fixtures exercise Gent's real adapters with synthetic responses and test credentials. They
cover native streaming, concurrent calls, cancellation, tool search and execution, structured
output, media, and recovery from saved conversations. Vertex authentication tests use local token
fixtures. Direct model test runs disable the default HTTP transport and mask host ADC. Only the
eligible live-provider harness gets an outbound transport. The Google chat tests use one local
server and a fixed dummy key. They reject a different port, a redirect off that server, or a
configured credential. The Gemini browser server ignores the project `.env` and personal keys.
The live harness rejects Google destinations, Google API key headers, and explicit Gemini model
names, including on a local gateway. The documentation and chat browsers use local pages. Their
test proxy rejects external HTTP requests and HTTPS tunnels without making an outbound connection.
Empty or populated Google settings give the same test scope. These checks establish Gent's
request, response, and recovery behavior. They cannot establish remote availability, current model
behavior, account permissions, quotas, billing, or Google's decision on the appeal.

To check the network restriction, run the command below. The rejection tests use an in-memory
transport or two local servers. A failed assertion cannot send the test request to Google.

```sh
go test ./integrationtest/liveclient -run Google -count=1
```

[google-terms]: https://cloud.google.com/terms/service-terms
[google-keys]: https://ai.google.dev/gemini-api/docs/api-key

### Review provider models before paid tests

For each release, search the official model catalog, pricing and capability or migration guides
for every eligible configured provider. Check which IDs the account can use. Read the previous
gate's request traces and the tests for fixed model IDs. Include text, image input, image
generation, native tools, programmatic calls, concurrency, and chat and recovery scenarios.

Compare the cost for this workload. Streaming calls use synchronous token rates. Compare input,
cached input and output separately. Include context-length tiers and image tool charges where
applicable. Request counts alone cannot establish a billed total. Retain a model-specific case
when a cheaper model cannot test that behavior. Record its exact ID and reason.

Save the decision in `scripts/model-reviews/<version>.json`. The
[v0.13.0 review](../scripts/model-reviews/v0.13.0.json) is a complete example. Record the review
date, sources, comparisons, selected models and any pins. Record the current explicit `MODEL`
and `IMAGE_MODEL` settings, including empty strings when the tests use defaults. The primary model
and image model in the review apply to the test processes. The application configuration stays
under its owner's control.

When one feature needs another model, add its ID and reason to `cases`. Use the model test name,
`chat-airline`, `chat-ecommerce`, or `chat-browser`. Other features use the primary model.

The gate checks the complete provider set before any paid test and copies the review to the report
directory. A missing entry or changed setting stops the gate. The live transport checks each
effective model against the reviewed IDs, including a model selected by a single request.
Use `GENT_RELEASE_MODEL_REVIEW` to select a review file in a different directory.

Qualify changed selections with the existing tests and their original checks and deadlines.
Keep failed qualifications and record the reason for any replacement. Retain the provider logs
and request traces with the selected IDs. Report the actual outcomes and exceptions in the release
notes. Google remains fixture-only.

### Live provider traffic

Live tests start at most one request every 500 milliseconds per provider by default. Each start
releases the schedule for the next caller, so streams can overlap. Set `GENT_TEST_<PROVIDER>_RPM`
to a positive request rate for your account. For example, set `GENT_TEST_OPENAI_RPM=15` for one
start every four seconds. A lower request rate in a provider response also applies.

Set `GENT_TEST_<PROVIDER>_TPM` to apply a local token budget over a rolling minute. The harness
reserves one input token per serialized request byte plus the requested maximum output. If the
test leaves the output maximum to the provider, it reserves 4,096 output tokens. These are local
estimates. Encoded images can cost far fewer tokens than their byte count. Select a budget that
can fit the largest test request. The harness reports an error before sending a request whose
reservation exceeds the local budget. It keeps the model input and output limits intact.

The harness uses advertised request and token limits, including separate project, input, and
output allowances. OpenAI and Anthropic can supply reset times. When a response supplies a
remaining allowance without a reset time, the harness reserves it over a minute. It also counts
its own admissions against each known per-minute limit, starting with the first request.
A 429 or 503 with `Retry-After` delays subsequent starts for that provider. Both a delay
in seconds and an HTTP date are supported. The caller receives the original status and body.
The harness adds no automatic retry to a test and keeps the original cancellation and deadlines.
[OpenAI rate limits](https://developers.openai.com/api/docs/guides/rate-limits) ·
[Anthropic rate limits](https://platform.claude.com/docs/en/api/rate-limits)

Each gate creates a private `live-requests.*` directory in its report directory. It starts one
feature process at a time per provider. A quota file carries the schedule across those processes.
For standalone tests that share a `GENT_LIVE_REPORT_DIR`, create the directory first and run one
process per provider at a time (`go test -p 1`). Parallel subtests share the schedule in memory.

Each provider has a JSON Lines trace in that directory. Each request record gives the UTC start
time, test, model, HTTP status, and provider request ID when available. A response record preserves
the provider's native response ID when available. Match the two records by `localCall`. Some
services return only a response ID. The trace omits request bodies, authorization, and raw headers.
Standalone tests without a report directory write these records to standard error.

The HTTP user agent includes `gent-live-tests/<version>` and the public repository URL. OpenRouter
also receives its app attribution headers. The gate uses the candidate version. You can set
`GENT_LIVE_VERSION` to identify a development build. Explanatory scenarios include the test
purpose in their instructions. Exact-input and replay tests retain their original user messages.
[Gent repository](https://github.com/rickchristie/gent)

### Live feature coverage

Discovery includes `TestNativeLive` as well as the `TestLive` groups. `TestNativeLive` checks
programmatic tool calls and search with programmatic calls for each eligible live provider. A failed
group fails the gate. Fixture tests do not replace these calls to real providers.
The programmatic-call check requires a complete program that uses the lookup result for the read.
It also checks every actual inner call against saved evidence. A corrected script can follow a
partial script failure; the earlier calls remain visible and must still match their full results.
Direct calls, split programs without a complete program, and missing operations do not pass.

The live chat browser selects the first configured provider among OpenAI, Anthropic, and xAI.
Configure at least one of these providers. This verifies real streaming and recovery
through the server and UI, in addition to the deterministic browser tests.

Live browser checks compare complete displayed answers and tool outcomes with accepted archive
evidence. They check original prompts in later effective requests and compare both replay paths.
Exact model wording, tool arguments, and first-attempt tool success are not interface guarantees.
A local native-response fixture checks a handled tool failure followed by success and nonliteral
answers. The demo checks retain their exact expected values. Browser evidence is saved before the
memory-only server stops; `CHAT_TEST_OUTPUT_DIR` selects its output directory.

Missing provider configuration is reported. At least one live provider is required. A local provider
needs both a URL and a model. Image generation is checked when its model is configured. State the
actual provider and image coverage in the release notes. Identify skipped checks as such.

Fix a failed check before publication. The release script verifies that the checked commit and
worktree did not change, then creates an annotated tag. After the push, it downloads the module from
the Go proxy, checks its contents, installs the released CLI, and creates the GitHub release.
If a check fails after the tag is pushed, keep the tag and investigate. Do not rewrite a public tag.

## Interactive scenario coverage

The streaming chat server replaces the interactive integration CLI. The original airline and
billing Go scenarios remain in the gate, including SearchChain, compaction, and JavaScript tool
variants. The gate also runs `TestLiveChatScenarios` over HTTP/SSE for both tasks with every
eligible live chat provider (OpenAI, Anthropic, and xAI). Run each task separately so it keeps
its 300-second test deadline. These calls verify the configured provider, streamed content, accepted
answers, and equivalent batch-only and RunStateSnapshot-plus-tail recovery. The demo browser gate
checks chat selection, reset during execution, stale replies, and the existing inspector flows.
