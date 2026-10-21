## hangar completion bash

Generate the autocompletion script for bash

### Synopsis

Generate the autocompletion script for the bash shell.

This script depends on the 'bash-completion' package.
If it is not installed already, you can install it via your OS's package manager.

To load completions in your current shell session:

	source <(hangar completion bash)

To load completions for every new session, execute once:

#### Linux:

	hangar completion bash > /etc/bash_completion.d/hangar

#### macOS:

	hangar completion bash > $(brew --prefix)/etc/bash_completion.d/hangar

You will need to start a new shell for this setup to take effect.


```
hangar completion bash
```

### Options

```
  -h, --help              help for bash
      --no-descriptions   disable completion descriptions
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

* [hangar completion](hangar_completion.md)	 - Generate the autocompletion script for the specified shell

