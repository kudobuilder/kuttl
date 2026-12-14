package kubernetes

import (
	"context"
	"fmt"
	"time"

	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilnet "k8s.io/apimachinery/pkg/util/net"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// WaitForDelete waits for the provided runtime objects to be deleted from cluster, up to duration.
// Retries on transient errors.
func WaitForDelete(cl client.Client, toDelete []client.Object, duration time.Duration) error {
	lastCheckMsg := ""
	err := wait.PollUntilContextTimeout(context.TODO(), 100*time.Millisecond, duration, true, func(ctx context.Context) (done bool, err error) {
		for _, obj := range toDelete {
			actual := &unstructured.Unstructured{}
			actual.SetGroupVersionKind(obj.GetObjectKind().GroupVersionKind())
			err = cl.Get(ctx, ObjectKey(obj), actual)
			if err == nil {
				lastCheckMsg = fmt.Sprintf("%v %s still exists", obj.GetObjectKind().GroupVersionKind(), obj.GetName())
				return false, nil
			}
			if !errors.IsNotFound(err) {
				lastCheckMsg = fmt.Sprintf("checking existence of %v %s failed: %v", obj.GetObjectKind().GroupVersionKind(), obj.GetName(), err)
				return false, nil
			}
		}

		return true, nil
	})
	if err != nil {
		return fmt.Errorf("timed out waiting for resource deletion (result of last check was: %q): %w", lastCheckMsg, err)
	}
	return nil
}

// DeleteWithRetry deletes obj, retrying on transient errors for up to duration.
// Any other error, including NotFound, is returned right away so that callers can handle it as before.
// A non-positive duration means a single attempt.
func DeleteWithRetry(cl client.Client, obj client.Object, duration time.Duration) error {
	if duration <= 0 {
		return cl.Delete(context.TODO(), obj)
	}
	var lastErr error
	err := wait.PollUntilContextTimeout(context.TODO(), 100*time.Millisecond, duration, true, func(ctx context.Context) (done bool, err error) {
		err = cl.Delete(ctx, obj)
		if err != nil && isTransientError(err) {
			// Keep the server error rather than the one caused by our own deadline.
			if lastErr == nil || ctx.Err() == nil {
				lastErr = err
			}
			return false, nil
		}
		return true, err
	})
	if err != nil && lastErr != nil && wait.Interrupted(err) {
		return fmt.Errorf("timed out retrying deletion (last error: %w): %w", lastErr, err)
	}
	return err
}

// isTransientError returns true for errors that are likely to go away if the request is retried,
// such as server timeouts, throttling, 5xx responses and dropped connections.
func isTransientError(err error) bool {
	return errors.IsServerTimeout(err) ||
		errors.IsTimeout(err) ||
		errors.IsTooManyRequests(err) ||
		errors.IsInternalError(err) ||
		errors.IsServiceUnavailable(err) ||
		errors.IsUnexpectedServerError(err) ||
		utilnet.IsConnectionRefused(err) ||
		utilnet.IsConnectionReset(err) ||
		utilnet.IsProbableEOF(err) ||
		utilnet.IsHTTP2ConnectionLost(err) ||
		utilnet.IsTimeout(err)
}
