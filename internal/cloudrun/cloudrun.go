// Package cloudrun moves services between Cloud Run and a lab's Knative
// Serving. Both implement the serving.knative.dev/v1 Service API, so the
// YAML of a Cloud Run service ('gcloud run services describe NAME --format
// export') runs in a lab once its GCP-only parts are removed, and a lab
// service can be checked against what Cloud Run supports before it is
// promoted.
package cloudrun

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
)

// ServiceGVR is the Knative (and Cloud Run) Service resource.
var ServiceGVR = schema.GroupVersionResource{Group: "serving.knative.dev", Version: "v1", Resource: "services"}

// DefaultNamespace holds services deployed to a lab with 'hangar cloudrun'.
const DefaultNamespace = "cloudrun"

// Labels hangar sets on the services it deploys.
const (
	LabelManagedBy = "app.kubernetes.io/managed-by"
	ManagedBy      = "hangar"
)

// Note is a change made in conversion, or why a setting does not carry over.
type Note struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

func (n Note) String() string { return n.Field + ": " + n.Message }

// runAnnotationNotes explain dropped Cloud Run settings that change behavior.
// Other run.googleapis.com annotations are bookkeeping and dropped silently.
var runAnnotationNotes = map[string]string{
	"run.googleapis.com/ingress":                       "ingress settings do not apply; the lab URL is reachable from this machine",
	"run.googleapis.com/cloudsql-instances":            "Cloud SQL connections are not available; point the service at a lab database (the data profile's PostgreSQL)",
	"run.googleapis.com/vpc-access-connector":          "VPC access does not apply; the service reaches what the lab cluster reaches",
	"run.googleapis.com/vpc-access-egress":             "VPC egress settings do not apply",
	"run.googleapis.com/network-interfaces":            "Direct VPC egress does not apply",
	"run.googleapis.com/execution-environment":         "the execution environment (gen1/gen2) does not apply",
	"run.googleapis.com/cpu-throttling":                "CPU is always allocated in the lab",
	"run.googleapis.com/startup-cpu-boost":             "startup CPU boost does not apply",
	"run.googleapis.com/secrets":                       "Secret Manager is not available; create Kubernetes Secrets instead",
	"run.googleapis.com/sessionAffinity":               "session affinity does not apply",
	"run.googleapis.com/encryption-key":                "customer-managed encryption keys do not apply",
	"run.googleapis.com/binary-authorization":          "Binary Authorization does not apply",
	"run.googleapis.com/default-url-disabled":          "the lab always serves a URL",
	"run.googleapis.com/invoker-iam-disabled":          "the lab URL needs no IAM invoker role",
	"run.googleapis.com/container-dependencies":        "container start order is not enforced; containers start together",
	"run.googleapis.com/gpu-zonal-redundancy-disabled": "GPUs are not available",
}

// metadataDrop are server-set fields removed from imported objects.
var metadataDrop = []string{"namespace", "uid", "resourceVersion", "generation", "creationTimestamp", "selfLink", "managedFields", "ownerReferences", "finalizers"}

// ToLab converts a Cloud Run service (or any Knative Service) into a Knative
// Service for namespace. GCP-only settings are dropped with notes.
func ToLab(obj map[string]any, namespace string) (*unstructured.Unstructured, []Note, error) {
	u := &unstructured.Unstructured{Object: deepCopy(obj)}
	if u.GetAPIVersion() != "serving.knative.dev/v1" || u.GetKind() != "Service" {
		return nil, nil, errdefs.WithHint(errdefs.Newf(errdefs.KindInvalidArgument, "expected a serving.knative.dev/v1 Service, got %s %s", u.GetAPIVersion(), u.GetKind()),
			"export a Cloud Run service with: gcloud run services describe NAME --region REGION --format export")
	}
	name := u.GetName()
	if errs := validation.IsDNS1035Label(name); len(errs) > 0 {
		return nil, nil, errdefs.Newf(errdefs.KindInvalidArgument, "service name %q: %s", name, strings.Join(errs, "; "))
	}
	var notes []Note
	note := func(field, msg string) { notes = append(notes, Note{Field: field, Message: msg}) }

	meta, _ := u.Object["metadata"].(map[string]any)
	for _, k := range metadataDrop {
		delete(meta, k)
	}
	u.SetNamespace(namespace)
	u.SetLabels(withLabel(dropPrefixed(u.GetLabels(), "cloud.googleapis.com/", "run.googleapis.com/", "serving.knative.dev/"), LabelManagedBy, ManagedBy))
	u.SetAnnotations(cleanAnnotations(u.GetAnnotations(), "metadata.annotations", note))
	delete(u.Object, "status")

	tmpl, _, _ := unstructured.NestedMap(u.Object, "spec", "template")
	if tmpl == nil {
		return nil, nil, errdefs.Newf(errdefs.KindInvalidArgument, "service %s has no spec.template", name)
	}
	if tm, ok := tmpl["metadata"].(map[string]any); ok {
		if rev, ok := tm["name"].(string); ok && rev != "" {
			delete(tm, "name")
			note("spec.template.metadata.name", fmt.Sprintf("revision name %s dropped; the lab names revisions itself", rev))
		}
		if l, ok := tm["labels"].(map[string]any); ok {
			tm["labels"] = toAny(dropPrefixed(toStrings(l), "run.googleapis.com/", "client.knative.dev/", "cloud.googleapis.com/"))
		}
		if a, ok := tm["annotations"].(map[string]any); ok {
			tm["annotations"] = toAny(cleanAnnotations(toStrings(a), "spec.template.metadata.annotations", note))
		}
	}
	spec, _ := tmpl["spec"].(map[string]any)
	if spec == nil {
		return nil, nil, errdefs.Newf(errdefs.KindInvalidArgument, "service %s has no spec.template.spec", name)
	}
	if sa, ok := spec["serviceAccountName"].(string); ok && strings.Contains(sa, "@") {
		delete(spec, "serviceAccountName")
		note("spec.template.spec.serviceAccountName", "the Google service account "+sa+" does not exist in the lab; the service runs with the namespace's default service account (use the gcp profile's emulators instead of Google APIs)")
	}
	containers, _ := spec["containers"].([]any)
	if len(containers) == 0 {
		return nil, nil, errdefs.Newf(errdefs.KindInvalidArgument, "service %s has no containers", name)
	}
	dropped := map[string]bool{}
	if vols, ok := spec["volumes"].([]any); ok {
		kept := vols[:0]
		for i, v := range vols {
			vm, _ := v.(map[string]any)
			vname, _ := vm["name"].(string)
			switch {
			case vm["csi"] != nil:
				dropped[vname] = true
				note(fmt.Sprintf("spec.template.spec.volumes[%d]", i), "Cloud Storage volume "+vname+" dropped; mount an emptyDir or use the gcp profile's Cloud Storage emulator")
			case vm["nfs"] != nil:
				dropped[vname] = true
				note(fmt.Sprintf("spec.template.spec.volumes[%d]", i), "NFS volume "+vname+" dropped")
			case vm["secret"] != nil:
				sec, _ := vm["secret"].(map[string]any)
				note(fmt.Sprintf("spec.template.spec.volumes[%d]", i), fmt.Sprintf("volume %s mounts Secret Manager secret %v in Cloud Run; in the lab it mounts the Kubernetes Secret of that name in namespace %s", vname, sec["secretName"], namespace))
				kept = append(kept, v)
			default:
				kept = append(kept, v)
			}
		}
		spec["volumes"] = kept
	}
	for i, c := range containers {
		cm, _ := c.(map[string]any)
		field := fmt.Sprintf("spec.template.spec.containers[%d]", i)
		if img, _ := cm["image"].(string); strings.Contains(strings.SplitN(img, "/", 2)[0], ".pkg.dev") {
			note(field+".image", "the lab pulls "+img+" without Google credentials; if the repository is private, push the image to the lab registry (localhost:5001) and deploy with --image")
		}
		if mounts, ok := cm["volumeMounts"].([]any); ok && len(dropped) > 0 {
			kept := mounts[:0]
			for _, m := range mounts {
				mm, _ := m.(map[string]any)
				if n, _ := mm["name"].(string); !dropped[n] {
					kept = append(kept, m)
				}
			}
			cm["volumeMounts"] = kept
		}
		if envs, ok := cm["env"].([]any); ok {
			for _, e := range envs {
				em, _ := e.(map[string]any)
				ref, _, _ := unstructured.NestedMap(em, "valueFrom", "secretKeyRef")
				if ref != nil {
					note(fmt.Sprintf("%s.env[%v]", field, em["name"]), fmt.Sprintf("reads Secret Manager secret %v (version %v) in Cloud Run; in the lab, create a Kubernetes Secret %v with key %v in namespace %s",
						ref["name"], ref["key"], ref["name"], ref["key"], namespace))
				}
			}
		}
	}
	if err := unstructured.SetNestedField(u.Object, tmpl, "spec", "template"); err != nil {
		return nil, nil, err
	}
	if traffic, ok, _ := unstructured.NestedSlice(u.Object, "spec", "traffic"); ok {
		pinned := slices.ContainsFunc(traffic, func(t any) bool {
			tm, _ := t.(map[string]any)
			r, _ := tm["revisionName"].(string)
			return r != ""
		})
		if pinned {
			_ = unstructured.SetNestedSlice(u.Object, []any{map[string]any{"latestRevision": true, "percent": int64(100)}}, "spec", "traffic")
			note("spec.traffic", "traffic pinned to Cloud Run revisions now goes 100% to the latest revision")
		}
	}
	return u, notes, nil
}

// Options describe a service like 'gcloud run deploy' flags.
type Options struct {
	Name      string
	Namespace string
	Image     string
	// Port is the container port requests go to (default 8080, as Cloud Run).
	Port int
	Env  map[string]string
	// Args override the image's command arguments.
	Args []string
	// MinInstances keeps instances warm; MaxInstances caps scale-out (0: no cap).
	MinInstances, MaxInstances int
	// Concurrency is requests per instance (0: Knative's default).
	Concurrency int
	CPU, Memory string
}

// FromOptions builds a Knative Service from deploy flags.
func FromOptions(o Options) (*unstructured.Unstructured, error) {
	if errs := validation.IsDNS1035Label(o.Name); len(errs) > 0 {
		return nil, errdefs.Newf(errdefs.KindInvalidArgument, "service name %q: %s", o.Name, strings.Join(errs, "; "))
	}
	if o.Image == "" {
		return nil, errdefs.New(errdefs.KindInvalidArgument, "an image is required (--image)")
	}
	port := o.Port
	if port == 0 {
		port = 8080
	}
	container := map[string]any{"image": o.Image, "ports": []any{map[string]any{"containerPort": int64(port)}}}
	if len(o.Env) > 0 {
		keys := slices.Sorted(maps.Keys(o.Env))
		env := make([]any, 0, len(keys))
		for _, k := range keys {
			env = append(env, map[string]any{"name": k, "value": o.Env[k]})
		}
		container["env"] = env
	}
	if len(o.Args) > 0 {
		container["args"] = toAnySlice(o.Args)
	}
	limits := map[string]any{}
	if o.CPU != "" {
		limits["cpu"] = o.CPU
	}
	if o.Memory != "" {
		limits["memory"] = o.Memory
	}
	if len(limits) > 0 {
		container["resources"] = map[string]any{"limits": limits}
	}
	ann := map[string]any{}
	if o.MinInstances > 0 {
		ann["autoscaling.knative.dev/min-scale"] = strconv.Itoa(o.MinInstances)
	}
	if o.MaxInstances > 0 {
		ann["autoscaling.knative.dev/max-scale"] = strconv.Itoa(o.MaxInstances)
	}
	tspec := map[string]any{"containers": []any{container}}
	if o.Concurrency > 0 {
		tspec["containerConcurrency"] = int64(o.Concurrency)
	}
	tmpl := map[string]any{"spec": tspec}
	if len(ann) > 0 {
		tmpl["metadata"] = map[string]any{"annotations": ann}
	}
	ns := o.Namespace
	if ns == "" {
		ns = DefaultNamespace
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "serving.knative.dev/v1",
		"kind":       "Service",
		"metadata":   map[string]any{"name": o.Name, "namespace": ns, "labels": map[string]any{LabelManagedBy: ManagedBy}},
		"spec":       map[string]any{"template": tmpl},
	}}, nil
}

// Summary is what 'hangar cloudrun list' shows of a service.
type Summary struct {
	Name           string `json:"name"`
	Namespace      string `json:"namespace"`
	URL            string `json:"url"`
	Ready          bool   `json:"ready"`
	Reason         string `json:"reason,omitempty"`
	LatestRevision string `json:"latestRevision,omitempty"`
	Image          string `json:"image,omitempty"`
}

// Summarize reads a Knative Service's status. browserPort rewrites the URL
// for a lab gateway that is not on 443 (0 leaves it).
func Summarize(u *unstructured.Unstructured, browserPort int) Summary {
	s := Summary{Name: u.GetName(), Namespace: u.GetNamespace()}
	s.URL, _, _ = unstructured.NestedString(u.Object, "status", "url")
	if s.URL != "" && browserPort > 0 && browserPort != 443 && strings.HasPrefix(s.URL, "https://") {
		s.URL += ":" + strconv.Itoa(browserPort)
	}
	s.LatestRevision, _, _ = unstructured.NestedString(u.Object, "status", "latestReadyRevisionName")
	if cs, ok, _ := unstructured.NestedSlice(u.Object, "spec", "template", "spec", "containers"); ok && len(cs) > 0 {
		if c, ok := cs[0].(map[string]any); ok {
			s.Image, _ = c["image"].(string)
		}
	}
	conds, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	byType := map[string]map[string]any{}
	for _, c := range conds {
		if cm, ok := c.(map[string]any); ok {
			byType[fmt.Sprint(cm["type"])] = cm
		}
	}
	ready := byType["Ready"]
	s.Ready = ready != nil && ready["status"] == "True"
	if !s.Ready {
		// Ready only says no revision is ready; the configuration carries
		// the revision's failure (an image that cannot be pulled, say).
		for _, t := range []string{"ConfigurationsReady", "RoutesReady", "Ready"} {
			if c := byType[t]; c != nil && c["status"] != "True" {
				s.Reason = strings.TrimSpace(fmt.Sprintf("%v %v", orEmpty(c["reason"]), orEmpty(c["message"])))
				if c["status"] == "False" {
					break
				}
			}
		}
	}
	if len(conds) == 0 {
		s.Reason = "not reconciled yet"
	}
	return s
}

func orEmpty(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

// cleanAnnotations drops run.googleapis.com and other GCP bookkeeping
// annotations, noting the ones whose behavior is lost.
func cleanAnnotations(in map[string]string, field string, note func(field, msg string)) map[string]string {
	out := map[string]string{}
	keys := slices.Sorted(maps.Keys(in))
	for _, k := range keys {
		switch {
		case strings.HasPrefix(k, "run.googleapis.com/"):
			if msg, ok := runAnnotationNotes[k]; ok {
				note(field+"["+k+"]", msg)
			}
		case k == "serving.knative.dev/creator", k == "serving.knative.dev/lastModifier",
			strings.HasPrefix(k, "client.knative.dev/"), k == "kubectl.kubernetes.io/last-applied-configuration":
		default:
			out[k] = in[k]
		}
	}
	return out
}

func dropPrefixed(in map[string]string, prefixes ...string) map[string]string {
	out := map[string]string{}
	for k, v := range in {
		if !slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(k, p) }) {
			out[k] = v
		}
	}
	return out
}

func withLabel(m map[string]string, k, v string) map[string]string {
	if m == nil {
		m = map[string]string{}
	}
	m[k] = v
	return m
}

func toStrings(m map[string]any) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = fmt.Sprint(v)
	}
	return out
}

func toAny(m map[string]string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func toAnySlice(s []string) []any {
	out := make([]any, len(s))
	for i, v := range s {
		out[i] = v
	}
	return out
}

func deepCopy(m map[string]any) map[string]any {
	return (&unstructured.Unstructured{Object: m}).DeepCopy().Object
}

// SortSummaries orders services by namespace and name.
func SortSummaries(s []Summary) {
	sort.Slice(s, func(i, j int) bool {
		if s[i].Namespace != s[j].Namespace {
			return s[i].Namespace < s[j].Namespace
		}
		return s[i].Name < s[j].Name
	})
}

// SetFirstImage replaces the image of a service's first container.
func SetFirstImage(obj map[string]any, image string) error {
	spec, _ := obj["spec"].(map[string]any)
	tmpl, _ := spec["template"].(map[string]any)
	tspec, _ := tmpl["spec"].(map[string]any)
	cs, _ := tspec["containers"].([]any)
	if len(cs) == 0 {
		return errdefs.New(errdefs.KindInvalidArgument, "the service has no containers")
	}
	c, _ := cs[0].(map[string]any)
	c["image"] = image
	return nil
}
