package kube

import "k8s.io/apimachinery/pkg/api/meta"

// lastAppliedAnnotation is written by `kubectl apply` and can be very large.
const lastAppliedAnnotation = "kubectl.kubernetes.io/last-applied-configuration"

// StripForCache is an informer TransformFunc that drops managedFields and the
// last-applied annotation before objects enter the cache. On busy clusters
// these are often the majority of an object's size and hangar never reads them.
func StripForCache(obj any) (any, error) {
	a, err := meta.Accessor(obj)
	if err != nil {
		return obj, nil //nolint:nilerr // tombstones and other non-objects pass through unchanged
	}
	a.SetManagedFields(nil)
	if ann := a.GetAnnotations(); ann != nil {
		if _, ok := ann[lastAppliedAnnotation]; ok {
			delete(ann, lastAppliedAnnotation)
			a.SetAnnotations(ann)
		}
	}
	return obj, nil
}
