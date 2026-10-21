## hangar ai add

Add or update an AI provider

```
hangar ai add NAME [flags]
```

### Options

```
      --base-url string          API base URL (default: the provider's public API, or the local Ollama app)
      --default                  make this the default provider
  -h, --help                     help for add
      --key-ref string           API key reference: env:VAR or keychain:NAME
      --model string             model name
      --no-vertex                gemini: switch back from Vertex AI to the Gemini API
      --type string              provider type: openai-compatible, anthropic, gemini, ollama, copilot
      --vertex-location string   gemini: Vertex AI location (default us-central1; 'global' for the global endpoint)
      --vertex-project string    gemini: use Vertex AI in this Google Cloud project (gcloud ADC credentials, no API key)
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

* [hangar ai](hangar_ai.md)	 - Configure AI providers for investigations and questions

