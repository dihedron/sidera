package sdk

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

// early is an engine whose timer fires before that of the caller.
type early struct{ pluginv1.ExecutorClient }

func (early) Exec(context.Context, *pluginv1.ExecRequest, ...grpc.CallOption) (*pluginv1.ExecResponse, error) {
	return nil, status.Error(codes.DeadlineExceeded, "late")
}

func TestExecEarlyDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := (Host{exec: early{}}).Exec(ctx, Script{}); err == nil || ctx.Err() == nil {
		t.Errorf("%v, but the time is not over: %v", err, ctx.Err())
	}
	// a deadline that is far away is another one: nobody waits for it
	far, cancel := context.WithTimeout(t.Context(), time.Hour)
	defer cancel()
	if _, err := (Host{exec: early{}}).Exec(far, Script{}); err == nil || far.Err() != nil {
		t.Errorf("%v, %v", err, far.Err())
	}
}
