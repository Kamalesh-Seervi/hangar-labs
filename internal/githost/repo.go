// Package githost talks to GitHub and GitHub Enterprise Server: the REST
// calls hangar needs to register a lab's repositories with Argo CD, to show
// the agent what changed in a GitOps repository, and to open pull requests.
// It is a small client without a third-party SDK: responses are bounded and
// errors are classified (errdefs) with a hint for the next step.
package githost

import (
	"net"
	"net/url"
	"regexp"
	"strings"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
)

// DefaultWeb is github.com's web URL, the default host.
const DefaultWeb = "https://github.com"

// Repo identifies a repository on a GitHub host.
type Repo struct {
	// Web is the host's web URL, such as https://github.com.
	Web   string
	Owner string
	Name  string
}

// FullName is "owner/name".
func (r Repo) FullName() string { return r.Owner + "/" + r.Name }

// Host is the host name (and port, if any) of the repository's host.
func (r Repo) Host() string { return HostOf(r.Web) }

// URL is the repository's web page.
func (r Repo) URL() string { return r.Web + "/" + r.Owner + "/" + r.Name }

// CloneURL is the HTTPS URL Git (and Argo CD) clone.
func (r Repo) CloneURL() string { return r.URL() + ".git" }

func (r Repo) String() string { return r.Host() + "/" + r.FullName() }

var (
	ownerRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}$`)
	nameRE  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
	// scpRE matches Git's scp-like SSH syntax: git@github.com:owner/name.git
	scpRE = regexp.MustCompile(`^[A-Za-z0-9._-]+@([A-Za-z0-9.-]+):(.+)$`)
)

// NormalizeWeb validates a host's web URL and returns it as scheme://host,
// lowercase and without a trailing slash; empty means github.com. Hosts are
// reached over HTTPS; plain HTTP is only accepted on loopback addresses
// (tests, local mirrors). GitHub Enterprise Server must be served at the
// root of its host.
func NormalizeWeb(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return DefaultWeb, nil
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errdefs.Newf(errdefs.KindInvalidArgument, "%q is not a host URL such as https://github.com", s)
	}
	if strings.Trim(u.Path, "/") != "" {
		return "", errdefs.WithHint(errdefs.Newf(errdefs.KindInvalidArgument, "%q has a path; give the host's root URL", s),
			"GitHub Enterprise Server is served at the root of its host, e.g. https://github.example.com")
	}
	host := strings.ToLower(u.Host)
	switch u.Scheme {
	case "https":
	case "http":
		if !isLoopback(host) {
			return "", errdefs.Newf(errdefs.KindInvalidArgument, "%q must use https (plain http is only accepted on loopback)", s)
		}
	default:
		return "", errdefs.Newf(errdefs.KindInvalidArgument, "%q must be an https URL", s)
	}
	return u.Scheme + "://" + host, nil
}

// HostOf returns the host (and port, if any) of a web URL.
func HostOf(web string) string {
	u, err := url.Parse(web)
	if err != nil || u.Host == "" {
		return strings.ToLower(strings.TrimPrefix(strings.TrimPrefix(web, "https://"), "http://"))
	}
	return strings.ToLower(u.Host)
}

// WebOf returns the web URL of a host: https://<host>, or http:// for
// loopback hosts.
func WebOf(host string) string {
	host = strings.ToLower(strings.TrimSpace(host))
	if isLoopback(host) {
		return "http://" + host
	}
	return "https://" + host
}

// APIURL returns the REST API base of a host's web URL: api.github.com for
// github.com, /api/v3 on GitHub Enterprise Server.
func APIURL(web string) string {
	if HostOf(web) == "github.com" {
		return "https://api.github.com"
	}
	return strings.TrimSuffix(web, "/") + "/api/v3"
}

// ValidHost reports whether s is a lowercase host name with an optional
// port, as used to key hosts in the configuration ("github.com",
// "ghe.corp.example:8443").
func ValidHost(s string) bool {
	if s == "" || s != strings.ToLower(s) || strings.ContainsAny(s, "/@ ?#") {
		return false
	}
	u, err := url.Parse("https://" + s)
	return err == nil && u.Host == s && u.Hostname() != ""
}

// ParseRepo reads a repository reference for the host at web: "owner/name",
// or a URL of a repository on that host (https://host/owner/name, with or
// without ".git").
func ParseRepo(web, ref string) (Repo, error) {
	web, err := NormalizeWeb(web)
	if err != nil {
		return Repo{}, err
	}
	ref = strings.TrimSpace(ref)
	if !strings.Contains(ref, "://") && !scpRE.MatchString(ref) {
		owner, name, ok := strings.Cut(strings.TrimSuffix(ref, ".git"), "/")
		if !ok {
			return Repo{}, errdefs.Newf(errdefs.KindInvalidArgument, "%q must be owner/name or a repository URL", ref)
		}
		return newRepo(web, owner, name, ref)
	}
	r, err := ParseRepoURL(ref)
	if err != nil {
		return Repo{}, err
	}
	if r.Host() != HostOf(web) {
		return Repo{}, errdefs.Newf(errdefs.KindInvalidArgument, "%q is not on %s", ref, web)
	}
	r.Web = web
	return r, nil
}

// ParseRepoURL reads a repository URL as Git and Argo CD write them:
// https://host/owner/name(.git), ssh://git@host/owner/name.git or
// git@host:owner/name.git. The repository's web URL is https://host.
func ParseRepoURL(s string) (Repo, error) {
	s = strings.TrimSpace(s)
	var host, path string
	if m := scpRE.FindStringSubmatch(s); m != nil && !strings.Contains(s, "://") {
		host, path = m[1], m[2]
	} else {
		u, err := url.Parse(s)
		if err != nil || u.Host == "" {
			return Repo{}, errdefs.Newf(errdefs.KindInvalidArgument, "%q is not a repository URL", s)
		}
		switch u.Scheme {
		case "https", "http":
			host = u.Host
		case "ssh", "git":
			host = u.Hostname() // an SSH port is not the web port
		default:
			return Repo{}, errdefs.Newf(errdefs.KindInvalidArgument, "%q is not a repository URL", s)
		}
		path = u.Path
	}
	parts := strings.Split(strings.TrimSuffix(strings.Trim(path, "/"), ".git"), "/")
	if len(parts) != 2 {
		return Repo{}, errdefs.Newf(errdefs.KindInvalidArgument, "%q is not a repository URL of the form https://host/owner/name", s)
	}
	return newRepo(WebOf(host), parts[0], parts[1], s)
}

func newRepo(web, owner, name, ref string) (Repo, error) {
	name = strings.TrimSuffix(name, ".git")
	if !ownerRE.MatchString(owner) || !nameRE.MatchString(name) || name == "." || name == ".." {
		return Repo{}, errdefs.Newf(errdefs.KindInvalidArgument, "%q is not a valid owner/name", ref)
	}
	return Repo{Web: web, Owner: owner, Name: name}, nil
}

func isLoopback(host string) bool {
	h := host
	if hh, _, err := net.SplitHostPort(host); err == nil {
		h = hh
	}
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(strings.Trim(h, "[]"))
	return ip != nil && ip.IsLoopback()
}

// SecretName is the keychain entry hangar uses for a host's token.
func SecretName(host string) string {
	return "git-" + strings.NewReplacer(":", "-", "[", "", "]", "").Replace(host)
}

// ShortSHA abbreviates a commit SHA for display.
func ShortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
