The application supplies adapters. The loop selects a role for each call. The following
examples assume `apiKey` and `modelName` come from your application settings.
Constructing an adapter does not run an agent task.

## OpenAI

{{example:model-openai}}

## Anthropic

{{example:model-anthropic}}

## Gemini

{{example:model-gemini}}

## Vertex AI

Supply `project`, `modelName`, and an uncached Google `auth.TokenProvider` named `tokens`. The
constructor loads credentials but does not request a model response. Omit `TokenProvider` to use
Application Default Credentials. Use only trusted credential configuration and endpoints.

{{example:model-vertex}}

## xAI

{{example:model-xai}}

With `ImageOutput`, the xAI adapter selects the generated image bytes. Grok can also send an
image display tag or an image function call with its prompt and options in an assistant message.
Grok can put a generation or edit operation in the tag name or in its `type` attribute.
It can also put the call inside `<grok:tool_call>` or `<tool_call>` and send the result ID in an
`<image>` or `<grok type="image">` tag.
For an `imagine_image_to_image` edit, Grok can send the source image ID and the edit prompt
as attributes or as named parameters in a `<grok:function_call>` message.
Gent keeps the original message in history. When the response includes a completed image,
a message containing only image tool markup adds no text to the image output. A caption still
goes through output validation.

## OpenRouter

{{example:model-openrouter}}

## DeepSeek

{{example:model-deepseek}}

## Local runtimes

Supply the runtime's `baseURL` and a model available on that runtime.

Ollama:

{{example:model-ollama}}

vLLM:

{{example:model-vllm}}

llama.cpp:

{{example:model-llamacpp}}

SGLang:

{{example:model-sglang}}

## Set a client or endpoint

For a compatible Responses endpoint, supply `baseURL`, `apiKey`, and `modelName`:

{{example:model-endpoint}}

Other adapters accept `models.Config`. Vertex AI has its own authentication configuration. Native
continuation belongs to the provider that created it. Do not change its provider label to force
incompatible data into another endpoint.

## Give the model to the Runner

Use the `model` from any constructor above:

{{example:model-runner}}

`gent.NewRuntime` copies the registry. Bind each role to a concurrency-safe adapter.
For example, bind `"reviewer"` and `"summary"` to different models. The loop and compactor
select these names independently. A missing role fails at dispatch. Gent never selects a
fallback provider. A loop that uses no model can omit `Config.Runtime`.

Use the Runner as shown in [Hello World](/start/hello-world/). To change bindings at recovery,
supply the new Runtime to the replacement Runner. An accepted operation keeps the response and
token usage of the original provider. Only new work uses the new binding.

See [ReAct loop settings](/agent/react/) for call options and [Provider
support](/reference/providers/) for adapter differences. A shared interface does not imply identical
model capabilities.
