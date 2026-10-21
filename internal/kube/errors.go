package kube

import (
	"errors"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	utilnet "k8s.io/apimachinery/pkg/util/net"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
)

// Classify maps Kubernetes API and transport errors onto hangar's error kinds
// so callers can decide on retries, exit codes and messages. Errors that
// already carry a kind are returned unchanged.
func Classify(err error) error {
	if err == nil || errdefs.KindOf(err) != errdefs.KindUnknown {
		return err
	}
	switch {
	case apierrors.IsNotFound(err):
		return errdefs.Wrap(errdefs.KindNotFound, err)
	case apierrors.IsAlreadyExists(err):
		return errdefs.Wrap(errdefs.KindAlreadyExists, err)
	case apierrors.IsConflict(err):
		return errdefs.Wrap(errdefs.KindConflict, err)
	case apierrors.IsInvalid(err), apierrors.IsBadRequest(err), apierrors.IsRequestEntityTooLargeError(err):
		return errdefs.Wrap(errdefs.KindInvalidArgument, err)
	case apierrors.IsForbidden(err):
		return errdefs.Wrap(errdefs.KindPermissionDenied, err)
	case apierrors.IsUnauthorized(err):
		return errdefs.WithHint(errdefs.Wrap(errdefs.KindUnauthenticated, err), "your kubeconfig credentials may have expired; log in again")
	case apierrors.IsServerTimeout(err), apierrors.IsTimeout(err), apierrors.IsTooManyRequests(err),
		apierrors.IsServiceUnavailable(err), apierrors.IsInternalError(err), apierrors.IsUnexpectedServerError(err):
		return errdefs.Wrap(errdefs.KindUnavailable, err)
	case meta.IsNoMatchError(err):
		return errdefs.WithHint(errdefs.Wrap(errdefs.KindFailedPrecondition, err), "the resource type is not installed in the cluster (missing CRD?)")
	case isConnectionError(err):
		return errdefs.Wrap(errdefs.KindUnavailable, err)
	case isRateLimiterDeadline(err):
		return errdefs.Wrap(errdefs.KindDeadlineExceeded, err)
	default:
		return err
	}
}

// isRateLimiterDeadline reports client-go's rate limiter refusing to wait
// past a context's deadline. It fails a request a moment before the context
// itself expires, with an error that does not wrap context.DeadlineExceeded.
func isRateLimiterDeadline(err error) bool {
	return strings.Contains(err.Error(), "would exceed context deadline")
}

func isConnectionError(err error) bool {
	if utilnet.IsConnectionRefused(err) || utilnet.IsConnectionReset(err) || utilnet.IsProbableEOF(err) {
		return true
	}
	var timeout interface{ Timeout() bool }
	return errors.As(err, &timeout) && timeout.Timeout()
}
