package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/app"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/blueprint"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/module"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/termui"
)

// DefaultProfiles are suggested for new labs.
var DefaultProfiles = []string{"gitops", "observability"}

type initOptions struct {
	file     string
	name     string
	provider string
	profiles []string
	workers  int
	force    bool
	git      string
	gitURL   string
	gitRepos []string
}

func newInitCmd(st *state) *cobra.Command {
	var o initOptions
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Create a hangar.yaml lab blueprint",
		Long: `Create a lab blueprint. On an interactive terminal hangar asks for the lab
name, provider and profiles; otherwise (or with --yes, or when flags are
given) it uses flags and defaults.`,
		Example: `  hangar init
  hangar init --name work-like --profiles gitops,observability --workers 2
  hangar init --git github --git-repo acme/platform-config   # Argo CD reads GitHub; no Gitea
  hangar init --yes   # accept all defaults`,
		Args:    cobra.NoArgs,
		GroupID: groupLab,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := st.app.Catalog()
			if err != nil {
				return err
			}
			if !cmd.Flags().Changed("name") {
				o.name = defaultLabName()
			}
			if st.interactive() && !anyChanged(cmd, "name", "provider", "profiles", "workers", "git", "git-url", "git-repo") {
				if err := promptInit(st, c, &o); err != nil {
					return err
				}
			}
			return runInit(st, c, o)
		},
	}
	f := cmd.Flags()
	f.StringVarP(&o.file, "file", "f", blueprint.DefaultFile, "blueprint file to write")
	f.StringVar(&o.name, "name", "", "lab name (default: derived from the current directory)")
	f.StringVar(&o.provider, "provider", string(blueprint.ProviderKind), "cluster provider: kind or crc")
	f.StringSliceVar(&o.profiles, "profiles", DefaultProfiles, "profiles to install on top of the base platform")
	f.IntVar(&o.workers, "workers", blueprint.DefaultWorkers, "number of worker nodes")
	f.BoolVar(&o.force, "force", false, "overwrite an existing blueprint")
	f.StringVar(&o.git, "git", "", "where Argo CD reads repositories from: gitea (in the lab, the default) or github")
	f.StringVar(&o.gitURL, "git-url", "", "GitHub Enterprise Server URL, with --git github (default https://github.com)")
	f.StringArrayVar(&o.gitRepos, "git-repo", nil, "GitHub repository for Argo CD, owner/name (repeatable; implies --git github)")
	return cmd
}

func runInit(st *state, _ *module.Catalog, o initOptions) error {
	if o.git == "" && (len(o.gitRepos) > 0 || o.gitURL != "") {
		o.git = string(blueprint.GitGitHub)
	}
	lab, est, err := st.app.NewBlueprint(app.NewLabInput{
		Name: o.name, Provider: blueprint.Provider(o.provider), Profiles: o.profiles, Workers: o.workers, WorkersSet: true,
		Git: blueprint.Git{Provider: blueprint.GitProvider(o.git), URL: o.gitURL, Repos: o.gitRepos},
	})
	if err != nil {
		return err
	}
	if err := blueprint.Write(o.file, lab, o.force); err != nil {
		return err
	}
	s := st.printer.Style
	out := st.streams.Out
	_, _ = fmt.Fprintf(out, "%s Wrote %s for lab %s\n\n", s.Green("✓"), o.file, s.Bold(lab.Metadata.Name))
	_, _ = fmt.Fprintf(out, "  %d modules: %s\n", len(est.Modules), strings.Join(est.Modules, ", "))
	_, _ = fmt.Fprintf(out, "  estimated requests: %.1f CPUs, %.1f GiB memory\n\n", float64(est.CPUMillis)/1000, float64(est.MemoryBytes)/(1<<30))
	_, _ = fmt.Fprintf(out, "Next: %s to preview, %s to create the lab.\n", s.Cyan("hangar plan"), s.Cyan("hangar up"))
	return nil
}

func promptInit(st *state, c *module.Catalog, o *initOptions) error {
	p := &prompter{in: bufio.NewReader(st.streams.In), out: st.streams.Out, style: st.printer.Style}
	_, _ = fmt.Fprintln(st.streams.Out, st.printer.Style.Bold("Create a hangar lab")+st.printer.Style.Dim(" (press enter to accept the default)"))

	var err error
	if o.name, err = p.askValid("Lab name", o.name, func(v string) error {
		lab := blueprint.New(v)
		return lab.Validate()
	}); err != nil {
		return err
	}
	if o.provider, err = p.askValid("Provider (kind, or crc for OpenShift Local)", o.provider, func(v string) error {
		if v != string(blueprint.ProviderKind) && v != string(blueprint.ProviderCRC) {
			return errors.New("enter kind or crc")
		}
		return nil
	}); err != nil {
		return err
	}

	_, _ = fmt.Fprintln(st.streams.Out, "\nProfiles (the base platform is always installed):")
	for _, prof := range c.Profiles() {
		if prof.Metadata.Name == module.BaseProfile {
			continue
		}
		_, _ = fmt.Fprintf(st.streams.Out, "  %-14s %s\n", prof.Metadata.Name, st.printer.Style.Dim(truncate(prof.Metadata.Description, 72)))
	}
	answer, err := p.askValid("Profiles (comma-separated, or none)", strings.Join(o.profiles, ","), func(v string) error {
		for _, name := range splitList(v) {
			if _, err := c.Profile(name); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	o.profiles = splitList(answer)

	if o.provider == string(blueprint.ProviderKind) {
		w, err := p.askValid("Worker nodes", strconv.Itoa(o.workers), func(v string) error {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 || n > 10 {
				return errors.New("enter a number from 0 to 10")
			}
			return nil
		})
		if err != nil {
			return err
		}
		o.workers, _ = strconv.Atoi(w)
	}
	_, _ = fmt.Fprintln(st.streams.Out)
	return nil
}

type prompter struct {
	in    *bufio.Reader
	out   io.Writer
	style termui.Style
}

// askValid prompts until validate accepts the answer (three attempts).
func (p *prompter) askValid(question, def string, validate func(string) error) (string, error) {
	for range 3 {
		_, _ = fmt.Fprintf(p.out, "%s %s: ", question, p.style.Dim("["+def+"]"))
		line, err := p.in.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", err
		}
		answer := strings.TrimSpace(line)
		if answer == "" {
			answer = def
		}
		if answer == "none" {
			answer = ""
		}
		verr := validate(answer)
		if verr == nil {
			return answer, nil
		}
		_, _ = fmt.Fprintf(p.out, "  %s %s\n", p.style.Red("✗"), verr)
		if errors.Is(err, io.EOF) {
			break
		}
	}
	return "", errdefs.Newf(errdefs.KindInvalidArgument, "no valid answer for %q", question)
}

func splitList(s string) []string {
	var out []string
	for item := range strings.SplitSeq(s, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

var invalidNameChars = regexp.MustCompile(`[^a-z0-9-]+`)

// defaultLabName derives a valid lab name from the working directory.
func defaultLabName() string {
	wd, err := os.Getwd()
	if err != nil {
		return "dev"
	}
	name := invalidNameChars.ReplaceAllString(strings.ToLower(filepath.Base(wd)), "-")
	name = strings.Trim(name, "-")
	if len(name) > 40 {
		name = strings.Trim(name[:40], "-")
	}
	if name == "" {
		return "dev"
	}
	return name
}

func anyChanged(cmd *cobra.Command, flags ...string) bool {
	for _, f := range flags {
		if cmd.Flags().Changed(f) {
			return true
		}
	}
	return false
}

// interactive reports whether prompts can be shown.
func (st *state) interactive() bool {
	if st.flags.yes {
		return false
	}
	in, ok := st.streams.In.(*os.File)
	return ok && termui.IsTerminal(in) && termui.IsTerminal(st.streams.Out)
}
