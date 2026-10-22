package engine

import (
	"context"
	"log/slog"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/helmx"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/kube"
)

// kubeCluster implements Cluster with client-go and the Helm SDK.
type kubeCluster struct {
	clients *kube.Clients
	applier *kube.Applier
	helm    *helmx.Client
}

// ConnectKube returns a Connect function for real clusters.
func ConnectKube(cacheDir string, log *slog.Logger) func(kubeconfig string) (Cluster, error) {
	return func(kubeconfig string) (Cluster, error) {
		clients, err := kube.Connect(kube.Target{Kubeconfig: kubeconfig})
		if err != nil {
			return nil, err
		}
		h, err := helmx.New(helmx.Options{Kubeconfig: kubeconfig, CacheDir: cacheDir, Log: log})
		if err != nil {
			return nil, err
		}
		return &kubeCluster{clients: clients, applier: clients.Applier(), helm: h}, nil
	}
}

func (k *kubeCluster) Ping(ctx context.Context) (string, error) { return k.clients.ServerVersion(ctx) }

func (k *kubeCluster) ServerTime(ctx context.Context) time.Time { return k.clients.ServerTime(ctx) }

func (k *kubeCluster) Apply(ctx context.Context, objs []*unstructured.Unstructured, ns string) error {
	_, err := k.applier.Apply(ctx, objs, kube.ApplyOptions{DefaultNamespace: ns, Force: true})
	return err
}

func (k *kubeCluster) WaitReady(ctx context.Context, objs []*unstructured.Unstructured, ns string, onProgress func([]kube.ObjectStatus)) error {
	return k.applier.WaitReady(ctx, objs, kube.WaitOptions{DefaultNamespace: ns, OnProgress: onProgress})
}

func (k *kubeCluster) Delete(ctx context.Context, objs []*unstructured.Unstructured, ns string) error {
	return k.applier.Delete(ctx, objs, kube.DeleteOptions{DefaultNamespace: ns})
}

func (k *kubeCluster) SecretData(ctx context.Context, namespace, name string) (map[string][]byte, error) {
	s, err := k.clients.Kube.CoreV1().Secrets(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, kube.Classify(err)
	}
	return s.Data, nil
}

func (k *kubeCluster) HelmApply(ctx context.Context, req helmx.Request) (helmx.Release, helmx.Outcome, error) {
	return k.helm.Apply(ctx, req)
}

func (k *kubeCluster) HelmUninstall(ctx context.Context, name, namespace string, timeout time.Duration) error {
	return k.helm.Uninstall(ctx, name, namespace, timeout)
}
