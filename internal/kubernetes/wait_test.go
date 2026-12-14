package kubernetes

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func testObj() *unstructured.Unstructured {
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(schema.GroupVersionKind{Group: "", Version: "v1", Kind: "ConfigMap"})
	obj.SetName("cm")
	obj.SetNamespace("default")
	return obj
}

func TestWaitForDelete_AlreadyGone(t *testing.T) {
	cl := fake.NewClientBuilder().Build()

	err := WaitForDelete(cl, []client.Object{testObj()}, time.Second*2)
	require.NoError(t, err)
}

func TestWaitForDelete_TransientErrorThenGone(t *testing.T) {
	callCount := 0
	cl := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
		Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
			callCount++
			if callCount <= 3 {
				return fmt.Errorf("transient API error")
			}
			return k8serrors.NewNotFound(schema.GroupResource{Resource: "configmaps"}, "cm")
		},
	}).Build()

	err := WaitForDelete(cl, []client.Object{testObj()}, time.Second*2)
	require.NoError(t, err)
	assert.Greater(t, callCount, 3)
}

func TestWaitForDelete_StillExistsThenGone(t *testing.T) {
	callCount := 0
	cl := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
		Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
			callCount++
			if callCount <= 2 {
				return nil
			}
			return k8serrors.NewNotFound(schema.GroupResource{Resource: "configmaps"}, "cm")
		},
	}).Build()

	err := WaitForDelete(cl, []client.Object{testObj()}, time.Second*2)
	require.NoError(t, err)
	assert.Greater(t, callCount, 2)
}

func TestWaitForDelete_PersistentErrorTimesOut(t *testing.T) {
	callCount := 0
	cl := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
		Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
			callCount++
			if callCount <= 2 {
				return fmt.Errorf("initial transient error")
			}
			return fmt.Errorf("persistent API error")
		},
	}).Build()

	err := WaitForDelete(cl, []client.Object{testObj()}, time.Second*2)
	assert.Error(t, err)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.ErrorContains(t, err, "result of last check was:")
	assert.ErrorContains(t, err, "failed: persistent API error")
	assert.NotContains(t, err.Error(), "initial transient error")
}

func TestDeleteWithRetry_AlreadyGone(t *testing.T) {
	cl := fake.NewClientBuilder().Build()

	err := DeleteWithRetry(cl, testObj(), time.Second*2)
	assert.True(t, k8serrors.IsNotFound(err), "expected NotFound, got %v", err)
}

func TestDeleteWithRetry_TransientErrorThenDeleted(t *testing.T) {
	callCount := 0
	cl := fake.NewClientBuilder().WithObjects(testObj()).WithInterceptorFuncs(interceptor.Funcs{
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			callCount++
			if callCount <= 3 {
				return k8serrors.NewServiceUnavailable("etcd leader changed")
			}
			return c.Delete(ctx, obj, opts...)
		},
	}).Build()

	err := DeleteWithRetry(cl, testObj(), time.Second*2)
	require.NoError(t, err)
	assert.Equal(t, 4, callCount)
	assert.True(t, k8serrors.IsNotFound(cl.Get(t.Context(), ObjectKey(testObj()), testObj())))
}

func TestDeleteWithRetry_PersistentTransientErrorTimesOut(t *testing.T) {
	callCount := 0
	cl := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
		Delete: func(context.Context, client.WithWatch, client.Object, ...client.DeleteOption) error {
			callCount++
			return k8serrors.NewTooManyRequests("slow down", 1)
		},
	}).Build()

	err := DeleteWithRetry(cl, testObj(), time.Second)
	require.Error(t, err)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.True(t, k8serrors.IsTooManyRequests(err), "expected the last API error to be wrapped, got %v", err)
	assert.ErrorContains(t, err, "timed out retrying deletion")
	assert.Greater(t, callCount, 1)
}

func TestDeleteWithRetry_NonTransientErrorFailsImmediately(t *testing.T) {
	callCount := 0
	cl := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
		Delete: func(context.Context, client.WithWatch, client.Object, ...client.DeleteOption) error {
			callCount++
			return k8serrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, "cm", fmt.Errorf("no RBAC"))
		},
	}).Build()

	start := time.Now()
	err := DeleteWithRetry(cl, testObj(), time.Second*5)
	assert.True(t, k8serrors.IsForbidden(err), "expected Forbidden, got %v", err)
	assert.Equal(t, 1, callCount)
	assert.Less(t, time.Since(start), time.Second)
}

func TestDeleteWithRetry_NotFoundIsReturnedImmediately(t *testing.T) {
	callCount := 0
	cl := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
		Delete: func(context.Context, client.WithWatch, client.Object, ...client.DeleteOption) error {
			callCount++
			return k8serrors.NewNotFound(schema.GroupResource{Resource: "configmaps"}, "cm")
		},
	}).Build()

	err := DeleteWithRetry(cl, testObj(), time.Second*5)
	assert.True(t, k8serrors.IsNotFound(err), "expected NotFound, got %v", err)
	assert.Equal(t, 1, callCount)
}

func TestDeleteWithRetry_ZeroDurationTriesOnce(t *testing.T) {
	callCount := 0
	cl := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
		Delete: func(context.Context, client.WithWatch, client.Object, ...client.DeleteOption) error {
			callCount++
			return k8serrors.NewServiceUnavailable("unavailable")
		},
	}).Build()

	err := DeleteWithRetry(cl, testObj(), 0)
	assert.True(t, k8serrors.IsServiceUnavailable(err), "expected ServiceUnavailable, got %v", err)
	assert.Equal(t, 1, callCount)
}

func TestIsTransientError(t *testing.T) {
	gr := schema.GroupResource{Resource: "configmaps"}
	tests := []struct {
		name      string
		err       error
		transient bool
	}{
		{"server timeout", k8serrors.NewServerTimeout(gr, "delete", 1), true},
		{"gateway timeout", k8serrors.NewTimeoutError("timeout", 1), true},
		{"too many requests", k8serrors.NewTooManyRequests("slow down", 1), true},
		{"internal error", k8serrors.NewInternalError(fmt.Errorf("boom")), true},
		{"bad gateway", k8serrors.NewGenericServerResponse(http.StatusBadGateway, "DELETE", gr, "cm", "", 0, true), true},
		{"service unavailable", k8serrors.NewServiceUnavailable("unavailable"), true},
		{"connection refused", &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}, true},
		{"connection reset", &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", syscall.ECONNRESET)}, true},
		{"unexpected EOF", &url.Error{Op: "Delete", URL: "https://127.0.0.1:6443/api/v1/namespaces/default/configmaps/cm", Err: io.ErrUnexpectedEOF}, true},
		{"not found", k8serrors.NewNotFound(gr, "cm"), false},
		{"forbidden", k8serrors.NewForbidden(gr, "cm", fmt.Errorf("no RBAC")), false},
		{"conflict", k8serrors.NewConflict(gr, "cm", fmt.Errorf("conflict")), false},
		{"bad request", k8serrors.NewBadRequest("bad"), false},
		{"plain error", fmt.Errorf("something else"), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.transient, isTransientError(tt.err))
		})
	}
}
