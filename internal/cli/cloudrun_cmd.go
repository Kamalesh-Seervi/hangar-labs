package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/cloudrun"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
)

func newCloudRunCmd(st *state) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "cloudrun",
		Aliases: []string{"run"},
		Short:   "Run Cloud Run services in the lab (Knative Serving)",
		Long: `Run Cloud Run services in the lab on Knative Serving, the open API Cloud Run
implements. Needs the gcp profile.

Deploy from flags like 'gcloud run deploy', or from the YAML of an existing
Cloud Run service ('gcloud run services describe NAME --format export'):
GCP-only settings (Cloud SQL, VPC access, Google service accounts, Secret
Manager) are dropped with a note on the local equivalent. Services answer at
https://<service>-<namespace>.<lab domain> and scale to zero when idle.`,
		GroupID: groupLab,
		Example: `  hangar cloudrun deploy hello --image gcr.io/knative-samples/helloworld-go --env TARGET=lab
  gcloud run services describe api --region us-central1 --format export > api.yaml
  hangar cloudrun deploy -f api.yaml --image localhost:5001/api:dev
  curl -k "$(hangar cloudrun url hello)"`,
	}
	cmd.AddCommand(newCloudRunDeployCmd(st), newCloudRunListCmd(st), newCloudRunURLCmd(st), newCloudRunDeleteCmd(st))
	return cmd
}

type cloudRunDeployResult struct {
	cloudrun.Summary
	Notes []cloudrun.Note `json:"notes,omitempty"`
}

func newCloudRunDeployCmd(st *state) *cobra.Command {
	var (
		file, namespace, image, cpu, memory string
		port, minInst, maxInst, concurrency int
		envs, args                          []string
		noWait                              bool
		timeout                             time.Duration
	)
	cmd := &cobra.Command{
		Use:   "deploy [NAME]",
		Short: "Deploy a service from flags or Cloud Run YAML",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, posArgs []string) error {
			ctx := cmd.Context()
			labName, err := st.labName(ctx)
			if err != nil {
				return err
			}
			env, err := parseEnv(envs)
			if err != nil {
				return err
			}
			var notes []cloudrun.Note
			ns := namespace
			if ns == "" {
				ns = cloudrun.DefaultNamespace
			}
			var svc *unstructured.Unstructured
			switch {
			case file != "":
				raw, err := readFileOrStdin(st, file)
				if err != nil {
					return err
				}
				var obj map[string]any
				if err := yaml.Unmarshal(raw, &obj); err != nil {
					return errdefs.Wrap(errdefs.KindInvalidArgument, fmt.Errorf("parsing %s: %w", file, err))
				}
				u, n, err := cloudrun.ToLab(obj, ns)
				if err != nil {
					return err
				}
				if len(posArgs) == 1 && posArgs[0] != u.GetName() {
					u.SetName(posArgs[0])
				}
				if image != "" {
					if err := cloudrun.SetFirstImage(u.Object, image); err != nil {
						return err
					}
					n = slices.DeleteFunc(n, func(x cloudrun.Note) bool { return x.Field == "spec.template.spec.containers[0].image" })
				}
				svc, notes = u, n
			default:
				if len(posArgs) == 0 {
					return errdefs.WithHint(errdefs.New(errdefs.KindInvalidArgument, "a service name is required"), "hangar cloudrun deploy NAME --image IMAGE, or -f service.yaml")
				}
				u, err := cloudrun.FromOptions(cloudrun.Options{
					Name: posArgs[0], Namespace: ns, Image: image, Port: port, Env: env, Args: args,
					MinInstances: minInst, MaxInstances: maxInst, Concurrency: concurrency, CPU: cpu, Memory: memory,
				})
				if err != nil {
					return err
				}
				svc = u
			}
			for _, n := range notes {
				_, _ = fmt.Fprintf(st.streams.ErrOut, "%s %s\n", st.printer.Style.Yellow("note:"), n)
			}
			wait := timeout
			if noWait {
				wait = 0
			}
			_, _ = fmt.Fprintf(st.streams.ErrOut, "Deploying %s/%s to lab %s…\n", svc.GetNamespace(), svc.GetName(), labName)
			sum, err := st.app.CloudRunDeploy(ctx, labName, svc, wait, func(msg string) {
				_, _ = fmt.Fprintf(st.streams.ErrOut, "  %s\n", msg)
			})
			if err != nil {
				return err
			}
			res := cloudRunDeployResult{Summary: sum, Notes: notes}
			return st.printer.Print(res, func(w io.Writer) error {
				s := st.printer.Style
				if !sum.Ready {
					_, err := fmt.Fprintf(w, "%s Service %s applied; not ready yet (%s).\n", s.Yellow("…"), sum.Name, cmpOr(sum.Reason, "reconciling"))
					return err
				}
				_, err := fmt.Fprintf(w, "%s Service %s is ready (revision %s)\n  %s\n", s.Green("✓"), sum.Name, sum.LatestRevision, s.Cyan(sum.URL))
				return err
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&file, "file", "f", "", "Cloud Run or Knative service YAML ('-' for standard input)")
	f.StringVar(&namespace, "namespace", "", "namespace (default "+cloudrun.DefaultNamespace+")")
	f.StringVar(&image, "image", "", "container image (with -f, replaces the first container's image)")
	f.IntVar(&port, "port", 0, "container port requests go to (default 8080)")
	f.StringArrayVar(&envs, "env", nil, "environment variable NAME=VALUE (repeatable)")
	f.StringArrayVar(&args, "args", nil, "container argument (repeatable)")
	f.IntVar(&minInst, "min-instances", 0, "instances kept running (0 scales to zero)")
	f.IntVar(&maxInst, "max-instances", 0, "maximum instances (0: no limit)")
	f.IntVar(&concurrency, "concurrency", 0, "maximum concurrent requests per instance")
	f.StringVar(&cpu, "cpu", "", "CPU limit, e.g. 1 or 500m")
	f.StringVar(&memory, "memory", "", "memory limit, e.g. 512Mi")
	f.BoolVar(&noWait, "no-wait", false, "return once applied, without waiting for the service to be ready")
	f.DurationVar(&timeout, "timeout", 5*time.Minute, "how long to wait for the service to be ready")
	return cmd
}

func parseEnv(list []string) (map[string]string, error) {
	out := map[string]string{}
	for _, kv := range list {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return nil, errdefs.Newf(errdefs.KindInvalidArgument, "--env %q: expected NAME=VALUE", kv)
		}
		out[k] = v
	}
	return out, nil
}

func readFileOrStdin(st *state, path string) ([]byte, error) {
	if path == "-" {
		return io.ReadAll(io.LimitReader(st.streams.In, 4<<20))
	}
	raw, err := os.ReadFile(path) //nolint:gosec // a file the user named
	if err != nil {
		return nil, errdefs.Wrap(errdefs.KindNotFound, err)
	}
	return raw, nil
}

func newCloudRunListCmd(st *state) *cobra.Command {
	var namespace string
	cmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List services in the lab",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			labName, err := st.labName(cmd.Context())
			if err != nil {
				return err
			}
			list, err := st.app.CloudRunList(cmd.Context(), labName, namespace)
			if err != nil {
				return err
			}
			return st.printer.Print(list, func(w io.Writer) error {
				if len(list) == 0 {
					_, err := fmt.Fprintln(w, "No services. Deploy one with 'hangar cloudrun deploy NAME --image IMAGE'.")
					return err
				}
				s := st.printer.Style
				_, _ = fmt.Fprintln(w, "NAME\tNAMESPACE\tREADY\tURL\tIMAGE")
				for _, r := range list {
					ready := s.Green("yes")
					if !r.Ready {
						ready = s.Yellow("no") + " (" + truncate(r.Reason, 50) + ")"
					}
					_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", r.Name, r.Namespace, ready, dash(r.URL), truncate(r.Image, 60))
				}
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&namespace, "namespace", "", "only this namespace (default: all)")
	return cmd
}

func newCloudRunURLCmd(st *state) *cobra.Command {
	var namespace string
	cmd := &cobra.Command{
		Use:   "url NAME",
		Short: "Print a service's URL",
		Args:  oneArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			labName, err := st.labName(cmd.Context())
			if err != nil {
				return err
			}
			s, err := st.app.CloudRunGet(cmd.Context(), labName, namespace, args[0])
			if err != nil {
				return err
			}
			if s.URL == "" {
				return errdefs.Newf(errdefs.KindFailedPrecondition, "service %s has no URL yet: %s", args[0], s.Reason)
			}
			_, err = fmt.Fprintln(st.streams.Out, s.URL)
			return err
		},
	}
	cmd.Flags().StringVar(&namespace, "namespace", cloudrun.DefaultNamespace, "namespace")
	return cmd
}

func newCloudRunDeleteCmd(st *state) *cobra.Command {
	var namespace string
	cmd := &cobra.Command{
		Use:     "delete NAME",
		Aliases: []string{"rm"},
		Short:   "Delete a service and its revisions",
		Args:    oneArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), time.Minute)
			defer cancel()
			labName, err := st.labName(ctx)
			if err != nil {
				return err
			}
			if err := st.app.CloudRunDelete(ctx, labName, namespace, args[0]); err != nil {
				return err
			}
			_, err = fmt.Fprintf(st.streams.Out, "Deleted service %s/%s.\n", namespace, args[0])
			return err
		},
	}
	cmd.Flags().StringVar(&namespace, "namespace", cloudrun.DefaultNamespace, "namespace")
	return cmd
}
