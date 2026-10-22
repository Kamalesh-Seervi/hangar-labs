package cli

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/module"
)

func newModuleCmd(st *state) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "module",
		Aliases: []string{"modules"},
		Short:   "Browse the module catalog",
		GroupID: groupLab,
	}
	cmd.AddCommand(newModuleListCmd(st), newModuleInfoCmd(st))
	return cmd
}

type moduleView struct {
	Name        string            `json:"name"`
	Title       string            `json:"title"`
	Category    string            `json:"category"`
	Version     string            `json:"version,omitempty"`
	Description string            `json:"description"`
	Profiles    []string          `json:"profiles"`
	DependsOn   []string          `json:"dependsOn,omitempty"`
	CPU         string            `json:"cpu"`
	Memory      string            `json:"memory"`
	Namespace   string            `json:"namespace"`
	Equivalents map[string]string `json:"equivalents,omitempty"`
	Endpoints   []string          `json:"endpoints,omitempty"`
	Docs        string            `json:"docs,omitempty"`
}

func viewOf(c *module.Catalog, m *module.Module) moduleView {
	v := moduleView{
		Name: m.Name(), Title: m.Metadata.Title, Category: m.Metadata.Category, Version: m.Version(),
		Description: m.Metadata.Description, Profiles: c.ProfilesOf(m.Name()), DependsOn: m.Spec.DependsOn,
		CPU: m.Spec.Resources.CPU, Memory: m.Spec.Resources.Memory, Namespace: m.Spec.Namespace,
		Equivalents: m.Metadata.Equivalents, Docs: m.Metadata.Docs,
	}
	for _, e := range m.Spec.Endpoints {
		v.Endpoints = append(v.Endpoints, e.Host)
	}
	return v
}

func newModuleListCmd(st *state) *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List available modules",
		Args:    cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			c, err := st.app.Catalog()
			if err != nil {
				return err
			}
			views := make([]moduleView, 0, len(c.Modules()))
			for _, m := range c.Modules() {
				views = append(views, viewOf(c, m))
			}
			return st.printer.Print(views, func(w io.Writer) error {
				_, _ = fmt.Fprintln(w, "NAME\tCATEGORY\tVERSION\tPROFILES\tCPU\tMEMORY\tOPENSHIFT EQUIVALENT")
				for i := range views {
					v := &views[i]
					_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", v.Name, v.Category, dash(v.Version),
						strings.Join(v.Profiles, ","), v.CPU, v.Memory, dash(v.Equivalents["openshift"]))
				}
				return nil
			})
		},
	}
}

func newModuleInfoCmd(st *state) *cobra.Command {
	return &cobra.Command{
		Use:   "info MODULE",
		Short: "Show details about a module",
		Args:  oneArg,
		ValidArgsFunction: func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
			c, err := st.app.Catalog()
			if err != nil {
				return nil, cobra.ShellCompDirectiveNoFileComp
			}
			var names []string
			for _, m := range c.Modules() {
				names = append(names, m.Name()+"\t"+m.Metadata.Title)
			}
			return names, cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(_ *cobra.Command, args []string) error {
			c, err := st.app.Catalog()
			if err != nil {
				return err
			}
			m, err := c.Module(args[0])
			if err != nil {
				return err
			}
			v := viewOf(c, m)
			s := st.printer.Style
			return st.printer.Print(v, func(w io.Writer) error {
				_, _ = fmt.Fprintf(w, "%s\t%s\n", s.Bold(v.Title), s.Dim("("+v.Name+")"))
				_, _ = fmt.Fprintf(w, "%s\n\n", v.Description)
				_, _ = fmt.Fprintf(w, "Category:\t%s\n", v.Category)
				if v.Version != "" {
					_, _ = fmt.Fprintf(w, "Version:\t%s\n", v.Version)
				}
				_, _ = fmt.Fprintf(w, "Namespace:\t%s\n", v.Namespace)
				_, _ = fmt.Fprintf(w, "Profiles:\t%s\n", strings.Join(v.Profiles, ", "))
				_, _ = fmt.Fprintf(w, "Depends on:\t%s\n", dash(strings.Join(v.DependsOn, ", ")))
				_, _ = fmt.Fprintf(w, "Resources:\t%s CPU, %s memory\n", v.CPU, v.Memory)
				for _, k := range []string{"openshift", "gcp"} {
					if eq := v.Equivalents[k]; eq != "" {
						_, _ = fmt.Fprintf(w, "%s equivalent:\t%s\n", map[string]string{"openshift": "OpenShift", "gcp": "GCP"}[k], eq)
					}
				}
				if len(v.Endpoints) > 0 {
					_, _ = fmt.Fprintf(w, "Endpoints:\t%s\n", strings.Join(v.Endpoints, ", "))
				}
				if v.Docs != "" {
					_, _ = fmt.Fprintf(w, "Docs:\t%s\n", v.Docs)
				}
				return nil
			})
		},
	}
}

func newProfileCmd(st *state) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "profile",
		Aliases: []string{"profiles"},
		Short:   "Browse module profiles",
		GroupID: groupLab,
	}
	cmd.AddCommand(&cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List profiles and the modules they install",
		Args:    cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			c, err := st.app.Catalog()
			if err != nil {
				return err
			}
			type profileView struct {
				Name        string   `json:"name"`
				Title       string   `json:"title"`
				Description string   `json:"description"`
				Modules     []string `json:"modules"`
			}
			var views []profileView
			for _, p := range c.Profiles() {
				views = append(views, profileView{p.Metadata.Name, p.Metadata.Title, p.Metadata.Description, p.Spec.Modules})
			}
			return st.printer.Print(views, func(w io.Writer) error {
				_, _ = fmt.Fprintln(w, "PROFILE\tMODULES\tDESCRIPTION")
				for _, v := range views {
					name := v.Name
					if name == module.BaseProfile {
						name += " (always)"
					}
					_, _ = fmt.Fprintf(w, "%s\t%s\t%s\n", name, strings.Join(v.Modules, ","), truncate(v.Description, 70))
				}
				return nil
			})
		},
	})
	return cmd
}
