package attest

import (
	"context"

	"github.com/spiffe/spire-plugin-sdk/pluginmain"
	workloadattestorv1 "github.com/spiffe/spire-plugin-sdk/proto/spire/plugin/agent/workloadattestor/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// attestor is the workload attestor of a SPIRE agent.
type attestor struct {
	workloadattestorv1.UnimplementedWorkloadAttestorServer
	socket string // of the worker
}

// Main is the program that a SPIRE agent starts as the workload attestor
// "sidera". It does not return. The socket comes from its command line, so
// that the agent's configuration needs no plugin_data.
func Main(socket string) {
	pluginmain.Serve(workloadattestorv1.WorkloadAttestorPluginServer(&attestor{socket: socket}))
}

// Attest gives the selectors of a process, and none for one that is no run.
// If the worker does not answer, it fails: the agent then has the selectors of
// its other attestors only, and says so in its log.
func (a *attestor) Attest(ctx context.Context, r *workloadattestorv1.AttestRequest) (*workloadattestorv1.AttestResponse, error) {
	selectors, err := Ask(ctx, a.socket, int(r.GetPid()))
	if err != nil {
		return nil, status.Error(codes.Unavailable, err.Error())
	}
	return &workloadattestorv1.AttestResponse{SelectorValues: selectors}, nil
}
