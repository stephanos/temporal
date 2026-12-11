package activity

import (
	"context"
	"fmt"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/temporalio/umpire/hosts/go/driver"
)

// Transport sends each call over its own gRPC connection to a frontend. A call waits for the
// connection to be ready, so an endpoint that cannot be reached never answers with a status:
// the call runs out its context, and that is a run error.
type Transport struct {
	conn *grpc.ClientConn
}

var _ driver.Transport = (*Transport)(nil)

// Dial opens a connection to the frontend at address; it connects on the first call.
func Dial(address string) (*Transport, error) {
	conn, err := grpc.NewClient(address, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", address, err)
	}
	return &Transport{conn: conn}, nil
}

// Close closes the connection.
func (t *Transport) Close() error {
	return t.conn.Close()
}

// Invoke sends request and fills response. Its error is a transport failure: the context
// ended before an answer, or an error that carries no status.
func (t *Transport) Invoke(ctx context.Context, method string, request, response proto.Message) (uint32, string, error) {
	err := t.conn.Invoke(ctx, method, request, response, grpc.WaitForReady(true))
	if err == nil {
		return 0, "", nil
	}
	if ctx.Err() != nil {
		return 0, "", fmt.Errorf("%s: %w", method, ctx.Err())
	}
	s, ok := status.FromError(err)
	if !ok {
		return 0, "", err
	}
	return uint32(s.Code()), s.Message(), nil
}
