package views

// GitPageView lists the GitHub hosts hangar can use.
type GitPageView struct {
	Hosts []GitHostCard
}

// GitHostCard is one GitHub host.
type GitHostCard struct {
	// ID is the host, safe for DOM ids.
	ID        string
	Host, URL string
	// Source is where the token comes from: keychain, env, gh or none.
	Source, SourceText, TokenRef, Error string
	Configured                          bool
	Labs                                []string
	// Repos prefills the access check with the labs' repositories.
	Repos string
}

// GitHostForm connects a host.
type GitHostForm struct {
	Host string
	// Mode is "token" (stored in the keychain) or "env".
	Mode, Env string
	Error     string
	Hints     []string
}

// GitTestView is the result of an access check.
type GitTestView struct {
	Host, Login, Source      string
	RateLimit, RateRemaining int
	Repos                    []GitRepoAccess
	Error                    string
	Hints                    []string
}

// GitRepoAccess is what the token may do with one repository.
type GitRepoAccess struct {
	Repo, URL, DefaultBranch, Error string
	Read, Write, Private            bool
}

// gitBlueprintExample shows a lab that reads GitHub.
const gitBlueprintExample = `spec:
  profiles: [gitops]
  git:
    provider: github                  # Gitea is not installed
    url: https://github.example.com   # GitHub Enterprise Server; omit for github.com
    repos:
      - acme/platform-config`
