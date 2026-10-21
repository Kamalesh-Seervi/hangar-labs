## hangar ai

Configure AI providers for investigations and questions

### Synopsis

Configure the language models hangar's AIOps agent uses.

Provider types:
  copilot             GitHub Copilot through the Copilot CLI (uses your Copilot
                      sign-in; no API key). Copilot runs the agent loop with
                      hangar's tools only; its shell and file tools are disabled.
  ollama              local models via the Ollama app (data stays on this machine)
  openai-compatible   OpenAI, a LiteLLM gateway, GitHub Models, vLLM, LM Studio:
                      anything speaking the OpenAI API
  anthropic           Claude models on Anthropic's API (prompt caching keeps
                      multi-step investigations cheap)
  gemini              Gemini models on the Gemini API (API key) or on Vertex AI
                      (--vertex-project; uses your gcloud ADC credentials)

API keys live in the OS keychain ('hangar ai login') or come from
environment variables (--key-ref env:VAR); they are never written to the
config file.

### Examples

```
  hangar ai add copilot --type copilot --model gpt-5-mini --default
  hangar ai add local --type ollama --model llama3.2
  hangar ai add claude --type anthropic --model claude-sonnet-4-5 --key-ref env:ANTHROPIC_API_KEY
  hangar ai add vertex --type gemini --model gemini-2.5-flash --vertex-project my-project
  hangar ai add gateway --type openai-compatible --base-url http://localhost:4000 --model github_copilot/gpt-5
  hangar ai login gateway
  hangar ai test
```

### Options

```
  -h, --help   help for ai
```

### Options inherited from parent commands

```
      --config string   path to the global config file (default $XDG_CONFIG_HOME/hangar/config.yaml)
      --lab string      lab to operate on (env HANGAR_LAB)
      --no-color        disable colored output (also honors NO_COLOR)
  -o, --output string   output format: table, json or yaml (default "table")
  -v, --verbose count   increase log verbosity (-v debug, -vv trace)
  -y, --yes             assume yes for confirmation prompts
```

### SEE ALSO

* [hangar](hangar.md)	 - A flight simulator for DevOps
* [hangar ai add](hangar_ai_add.md)	 - Add or update an AI provider
* [hangar ai default](hangar_ai_default.md)	 - Set the default AI provider
* [hangar ai list](hangar_ai_list.md)	 - List configured AI providers
* [hangar ai login](hangar_ai_login.md)	 - Store a provider's API key in the OS keychain
* [hangar ai models](hangar_ai_models.md)	 - List the models a provider offers
* [hangar ai remove](hangar_ai_remove.md)	 - Remove an AI provider (and its keychain entry)
* [hangar ai test](hangar_ai_test.md)	 - Send a small request to check a provider and its tool calling

