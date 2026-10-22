## hangar git

Connect GitHub or GitHub Enterprise Server for GitOps labs and the AI agent

### Synopsis

A lab can read its GitOps repositories from GitHub instead of running Gitea:

  spec:
    profiles: [gitops]
    git:
      provider: github                # Gitea is not installed
      url: https://github.example.com # GitHub Enterprise Server; omit for github.com
      repos: [acme/platform-config]

'hangar up' registers the repositories in Argo CD with the host's token.
The AI agent uses the same token to see what changed in a GitOps
repository, and to propose fixes as pull requests that you approve.

The token comes from 'hangar git login' (kept in the OS keychain), from an
environment variable (--env), or, without either, from your GitHub CLI login
(gh auth token). A fine-grained token needs Contents read on the
repositories; opening pull requests also needs Contents and Pull requests
write.

### Examples

```
  hangar git login                     # github.com; paste a token
  hangar git login github.example.com --env GHE_TOKEN
  hangar git test --repo acme/platform-config
  hangar git test --lab shop           # the repositories of lab shop
```

### Options

```
  -h, --help   help for git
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
* [hangar git list](hangar_git_list.md)	 - List GitHub hosts and where their tokens come from
* [hangar git login](hangar_git_login.md)	 - Store a GitHub token in the OS keychain
* [hangar git remove](hangar_git_remove.md)	 - Forget a GitHub host and delete its token from the keychain
* [hangar git test](hangar_git_test.md)	 - Check a GitHub token and its access to repositories

