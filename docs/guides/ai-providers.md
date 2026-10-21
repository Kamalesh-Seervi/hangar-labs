# AI providers

Investigations, `hangar ask` and the dashboard's analyses run on a model of
your choice. Detection never needs one. Configure as many providers as you
like and pick a default:

```sh
hangar ai add NAME --type TYPE --model MODEL [--default]
hangar ai list
hangar ai test [NAME]          # a small request that also checks tool calling
hangar ai default NAME
hangar ai models NAME          # what the endpoint offers
hangar ai remove NAME
```

The dashboard's **Settings** page lists the providers and tests them with
one click.

| Type | Runs on | Credentials | Data leaves this machine |
|---|---|---|---|
| `copilot` | GitHub Copilot, through the Copilot CLI | Your Copilot sign-in | yes |
| `anthropic` | Claude on Anthropic's API, or a compatible gateway | API key | yes |
| `gemini` | Gemini API, or Vertex AI | API key, or gcloud credentials for Vertex | yes |
| `ollama` | Local models in the Ollama app | none | no |
| `openai-compatible` | OpenAI, LiteLLM, GitHub Models, vLLM, LM Studio and others | API key, often optional | treated as yes |

## GitHub Copilot

Uses your Copilot subscription through the GitHub Copilot CLI: install it,
sign in once, then add the provider.

```sh
brew install --cask copilot-cli     # or: npm install -g @github/copilot
copilot                             # sign in, then exit
hangar ai add copilot --type copilot --model gpt-5-mini --default
hangar ai models copilot            # the models your plan includes
```

```text
auto
claude-haiku-4.5
claude-sonnet-5.5
gemini-3.8-flash
gpt-5.6-sol
…
```

hangar drives the agent loop with its own tools only: Copilot's shell and
file tools are disabled, and it runs in an empty working directory. Check
whether your organization's Copilot policy allows personal projects before
using an enterprise seat.

## Anthropic (Claude)

```sh
hangar ai add claude --type anthropic --model claude-sonnet-4-5
hangar ai login claude              # paste the API key; it goes to the OS keychain
```

or reference an environment variable: `--key-ref env:ANTHROPIC_API_KEY`.
hangar marks the tools, system prompt and conversation for prompt caching,
so every step of an investigation re-reads the shared prefix at a tenth of
the price. `--base-url` points at a compatible gateway.

## Gemini and Vertex AI

With an API key from Google AI Studio:

```sh
hangar ai add gemini --type gemini --model gemini-2.5-flash
hangar ai login gemini
```

On Vertex AI, with your gcloud credentials and no key:

```sh
gcloud auth application-default login
hangar ai add vertex --type gemini --model gemini-2.5-flash \
  --vertex-project my-project --vertex-location us-central1      # or global
```

hangar requests short-lived access tokens from Application Default
Credentials and never stores them. `--no-vertex` switches back to the Gemini
API.

## Ollama (local and private)

Nothing leaves your machine, which also makes Ollama the only kind of
provider allowed for attached clusters with the default `local-only` data
policy.

```sh
brew install ollama && brew services start ollama
ollama pull qwen3:8b
hangar ai add local --type ollama --model qwen3:8b
hangar ai test local
```

Choose a model that supports tool calling (Qwen 3, Llama 3.1 and later,
Mistral Small, …); `hangar ai test` tells you if it does not. Investigations
need a capable model: small models answer, but miss evidence more often.

## OpenAI-compatible endpoints

One type covers every API that speaks OpenAI's chat completions with tools:

| Service | Example |
|---|---|
| OpenAI | `--model gpt-4.1 --key-ref env:OPENAI_API_KEY` |
| LiteLLM (including its GitHub Copilot models) | `--base-url http://localhost:4000/v1 --model gpt-4.1 --key-ref env:LITELLM_API_KEY` |
| GitHub Models | `--base-url https://models.github.ai/inference --model openai/gpt-4.1 --key-ref env:GITHUB_TOKEN` |
| vLLM | `--base-url http://localhost:8000/v1 --model Qwen/Qwen3-8B` |
| LM Studio | `--base-url http://localhost:1234/v1 --model qwen3-8b` |

```sh
hangar ai add litellm --type openai-compatible --base-url http://localhost:4000/v1 \
  --model gpt-4.1 --key-ref env:LITELLM_API_KEY
```

hangar treats these as cloud providers for data policies, since a local
gateway may forward to a cloud model.

## Keys and privacy

- API keys live in the OS keychain (`hangar ai login NAME` stores them under
  `ai-NAME`) or come from environment variables (`--key-ref env:VAR`). They
  are never written to the config file.
- What the model sees is tool output: redacted (tokens, keys, connection
  strings, high-entropy strings), with Secret values and environment
  variable values never read.
- For attached clusters, the data policy decides which providers may be
  used; see [Attached clusters](attached-clusters.md).

## Choosing a model

Investigations reward careful reasoning over speed: use a strong model by
default (for example Claude Sonnet or GPT-5 through Copilot) and switch per
run with `--provider`:

```sh
hangar investigate 7x2k9q1m --provider local
```
