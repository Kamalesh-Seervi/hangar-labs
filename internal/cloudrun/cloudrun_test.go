package cloudrun

import (
	"bytes"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
)

// exported is what 'gcloud run services describe hello --format export' prints.
const exported = `
apiVersion: serving.knative.dev/v1
kind: Service
metadata:
  annotations:
    run.googleapis.com/client-name: gcloud
    run.googleapis.com/ingress: all
    run.googleapis.com/ingress-status: all
    serving.knative.dev/creator: someone@example.com
    team: payments
  labels:
    cloud.googleapis.com/location: us-central1
    app: hello
  name: hello
  namespace: '123456789'
  uid: 7f6e
  resourceVersion: AAYk
  generation: 3
spec:
  template:
    metadata:
      annotations:
        autoscaling.knative.dev/maxScale: '100'
        run.googleapis.com/cloudsql-instances: proj:us-central1:db
        run.googleapis.com/client-name: gcloud
        run.googleapis.com/startup-cpu-boost: 'true'
      labels:
        run.googleapis.com/startupProbeType: Default
        version: v3
      name: hello-00003-xyz
    spec:
      containerConcurrency: 80
      timeoutSeconds: 300
      serviceAccountName: hello@proj.iam.gserviceaccount.com
      containers:
      - image: us-docker.pkg.dev/proj/repo/hello@sha256:abc
        ports:
        - containerPort: 8080
          name: http1
        env:
        - name: DB_PASSWORD
          valueFrom:
            secretKeyRef: {key: latest, name: db-password}
        - name: MODE
          value: prod
        resources:
          limits: {cpu: 1000m, memory: 512Mi}
        volumeMounts:
        - {mountPath: /data, name: bucket}
        - {mountPath: /secrets, name: api-key}
      volumes:
      - name: bucket
        csi:
          driver: gcsfuse.run.googleapis.com
          volumeAttributes: {bucketName: my-bucket}
      - name: api-key
        secret:
          secretName: api-key
  traffic:
  - percent: 100
    latestRevision: true
  - revisionName: hello-00002-abc
    tag: old
    percent: 0
status:
  url: https://hello-abc-uc.a.run.app
`

func parse(t *testing.T, doc string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := yaml.Unmarshal([]byte(doc), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestToLab(t *testing.T) {
	t.Parallel()
	in := parse(t, exported)
	u, notes, err := ToLab(in, DefaultNamespace)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := in["status"]; !ok {
		t.Fatal("the input must not be modified")
	}
	if u.GetNamespace() != "cloudrun" || u.GetUID() != "" || u.GetResourceVersion() != "" || u.GetGeneration() != 0 || u.Object["status"] != nil {
		t.Fatalf("server fields kept: %v", u.Object["metadata"])
	}
	if l := u.GetLabels(); l["app"] != "hello" || l[LabelManagedBy] != ManagedBy || l["cloud.googleapis.com/location"] != "" {
		t.Errorf("labels = %v", l)
	}
	if a := u.GetAnnotations(); len(a) != 1 || a["team"] != "payments" {
		t.Errorf("annotations = %v", a)
	}
	tmplAnn, _, _ := unstructured.NestedStringMap(u.Object, "spec", "template", "metadata", "annotations")
	if len(tmplAnn) != 1 || tmplAnn["autoscaling.knative.dev/maxScale"] != "100" {
		t.Errorf("template annotations = %v", tmplAnn)
	}
	tmplLabels, _, _ := unstructured.NestedStringMap(u.Object, "spec", "template", "metadata", "labels")
	if len(tmplLabels) != 1 || tmplLabels["version"] != "v3" {
		t.Errorf("template labels = %v", tmplLabels)
	}
	if rev, _, _ := unstructured.NestedString(u.Object, "spec", "template", "metadata", "name"); rev != "" {
		t.Error("the revision name must be dropped")
	}
	if sa, _, _ := unstructured.NestedString(u.Object, "spec", "template", "spec", "serviceAccountName"); sa != "" {
		t.Error("the Google service account must be dropped")
	}
	vols, _, _ := unstructured.NestedSlice(u.Object, "spec", "template", "spec", "volumes")
	cs, _, _ := unstructured.NestedSlice(u.Object, "spec", "template", "spec", "containers")
	mounts := cs[0].(map[string]any)["volumeMounts"].([]any)
	if len(vols) != 1 || len(mounts) != 1 || mounts[0].(map[string]any)["name"] != "api-key" {
		t.Errorf("volumes = %v, mounts = %v", vols, mounts)
	}
	traffic, _, _ := unstructured.NestedSlice(u.Object, "spec", "traffic")
	if len(traffic) != 1 || traffic[0].(map[string]any)["latestRevision"] != true {
		t.Errorf("traffic = %v", traffic)
	}
	if c, _, _ := unstructured.NestedFieldNoCopy(u.Object, "spec", "template", "spec", "containerConcurrency"); c != float64(80) {
		t.Errorf("concurrency = %v", c)
	}

	all := ""
	for _, n := range notes {
		all += n.String() + "\n"
	}
	for _, want := range []string{
		"metadata.annotations[run.googleapis.com/ingress]: ingress settings",
		"[run.googleapis.com/cloudsql-instances]: Cloud SQL",
		"[run.googleapis.com/startup-cpu-boost]",
		"spec.template.metadata.name: revision name hello-00003-xyz",
		"serviceAccountName: the Google service account hello@proj.iam.gserviceaccount.com",
		"volumes[0]: Cloud Storage volume bucket dropped",
		"volumes[1]: volume api-key mounts Secret Manager secret api-key",
		"env[DB_PASSWORD]: reads Secret Manager secret db-password (version latest)",
		"containers[0].image: the lab pulls us-docker.pkg.dev/proj/repo/hello@sha256:abc",
		"spec.traffic: traffic pinned",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("notes lack %q:\n%s", want, all)
		}
	}
	if strings.Contains(all, "client-name") || strings.Contains(all, "ingress-status") {
		t.Errorf("bookkeeping annotations need no note:\n%s", all)
	}
}

func TestToLabRejects(t *testing.T) {
	t.Parallel()
	for name, doc := range map[string]string{
		"not a service": "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: web}\n",
		"bad name":      "apiVersion: serving.knative.dev/v1\nkind: Service\nmetadata: {name: Web_1}\nspec: {template: {spec: {containers: [{image: x}]}}}\n",
		"no template":   "apiVersion: serving.knative.dev/v1\nkind: Service\nmetadata: {name: web}\nspec: {}\n",
		"no containers": "apiVersion: serving.knative.dev/v1\nkind: Service\nmetadata: {name: web}\nspec: {template: {spec: {}}}\n",
	} {
		if _, _, err := ToLab(parse(t, doc), "x"); !errdefs.Is(err, errdefs.KindInvalidArgument) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	// A plain Knative service passes without notes.
	u, notes, err := ToLab(parse(t, "apiVersion: serving.knative.dev/v1\nkind: Service\nmetadata: {name: web}\nspec: {template: {spec: {containers: [{image: ghcr.io/x/web:1}]}}}\n"), "apps")
	if err != nil || len(notes) != 0 || u.GetNamespace() != "apps" {
		t.Fatalf("plain = %v, %v, %v", u, notes, err)
	}
}

func TestFromOptions(t *testing.T) {
	t.Parallel()
	u, err := FromOptions(Options{
		Name: "hello", Image: "ghcr.io/knative/helloworld-go:latest", Env: map[string]string{"TARGET": "lab", "A": "1"},
		Args: []string{"--verbose"}, MinInstances: 1, MaxInstances: 3, Concurrency: 10, CPU: "500m", Memory: "256Mi",
	})
	if err != nil {
		t.Fatal(err)
	}
	out, _ := yaml.Marshal(u.Object)
	for _, want := range []string{
		"namespace: cloudrun", "containerPort: 8080", "name: A", "name: TARGET", "autoscaling.knative.dev/min-scale: \"1\"",
		"autoscaling.knative.dev/max-scale: \"3\"", "containerConcurrency: 10", "cpu: 500m", "memory: 256Mi", "- --verbose", LabelManagedBy,
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("service lacks %q:\n%s", want, out)
		}
	}
	if bytes.Index(out, []byte("name: A")) > bytes.Index(out, []byte("name: TARGET")) {
		t.Error("environment variables must be sorted")
	}
	if _, err := FromOptions(Options{Name: "hello"}); !errdefs.Is(err, errdefs.KindInvalidArgument) {
		t.Errorf("no image = %v", err)
	}
	if _, err := FromOptions(Options{Name: "-bad", Image: "x"}); !errdefs.Is(err, errdefs.KindInvalidArgument) {
		t.Errorf("bad name = %v", err)
	}
}

func TestSummarize(t *testing.T) {
	t.Parallel()
	u := &unstructured.Unstructured{Object: parse(t, `
apiVersion: serving.knative.dev/v1
kind: Service
metadata: {name: hello, namespace: cloudrun}
spec: {template: {spec: {containers: [{image: ghcr.io/x/hello:1}]}}}
status:
  url: https://hello-cloudrun.hangar.localhost
  latestReadyRevisionName: hello-00001
  conditions:
  - {type: ConfigurationsReady, status: "True"}
  - {type: Ready, status: "True"}
`)}
	s := Summarize(u, 8443)
	if s.URL != "https://hello-cloudrun.hangar.localhost:8443" || !s.Ready || s.LatestRevision != "hello-00001" || s.Image != "ghcr.io/x/hello:1" {
		t.Fatalf("summary = %+v", s)
	}
	if s := Summarize(u, 443); s.URL != "https://hello-cloudrun.hangar.localhost" {
		t.Fatalf("port 443 = %s", s.URL)
	}
	failing := u.DeepCopy()
	_ = unstructured.SetNestedSlice(failing.Object, []any{map[string]any{"type": "Ready", "status": "False", "reason": "RevisionMissing", "message": "image pull failed"}}, "status", "conditions")
	if s := Summarize(failing, 0); s.Ready || s.Reason != "RevisionMissing image pull failed" {
		t.Fatalf("failing = %+v", s)
	}
	// The configuration's failure explains the service's.
	broken := u.DeepCopy()
	_ = unstructured.SetNestedSlice(broken.Object, []any{
		map[string]any{"type": "ConfigurationsReady", "status": "False", "reason": "RevisionFailed", "message": "Unable to fetch image"},
		map[string]any{"type": "Ready", "status": "False", "reason": "RevisionMissing", "message": "no ready Revision"},
		map[string]any{"type": "RoutesReady", "status": "False", "reason": "RevisionMissing", "message": "no ready Revision"},
	}, "status", "conditions")
	if s := Summarize(broken, 0); s.Ready || s.Reason != "RevisionFailed Unable to fetch image" {
		t.Fatalf("broken = %+v", s)
	}
	fresh := u.DeepCopy()
	delete(fresh.Object, "status")
	if s := Summarize(fresh, 0); s.Ready || s.Reason != "not reconciled yet" {
		t.Fatalf("fresh = %+v", s)
	}
	list := []Summary{{Namespace: "b", Name: "a"}, {Namespace: "a", Name: "z"}, {Namespace: "a", Name: "b"}}
	SortSummaries(list)
	if list[0].Name != "b" || list[1].Name != "z" || list[2].Namespace != "b" {
		t.Fatalf("sorted = %+v", list)
	}
}
