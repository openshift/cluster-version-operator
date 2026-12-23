package readiness

import (
	"context"
	"net"
	"os"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/encoding"
	"google.golang.org/grpc/mem"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/types/known/structpb"
)

// fakeRegistry is an in-memory operator-registry stand-in that records the request and streams canned blobs.
type fakeRegistry struct {
	blobs []*structpb.Struct
	err   error

	method string
	header []string
	req    []byte
}

// handle serves any method, so the test can assert on the method name the client used.
func (f *fakeRegistry) handle(_ any, stream grpc.ServerStream) error {
	f.method, _ = grpc.MethodFromServerStream(stream)
	md, _ := metadata.FromIncomingContext(stream.Context())
	f.header = md.Get("x-acknowledge-experimental")
	if err := stream.RecvMsg(&f.req); err != nil {
		return err
	}
	if f.err != nil {
		return f.err
	}
	for _, b := range f.blobs {
		if err := stream.SendMsg(b); err != nil {
			return err
		}
	}
	return nil
}

// rawServerCodec receives requests as raw bytes and encodes responses with the standard proto codec.
type rawServerCodec struct{}

func (rawServerCodec) Marshal(v any) (mem.BufferSlice, error) {
	return encoding.GetCodecV2("proto").Marshal(v)
}

func (rawServerCodec) Unmarshal(data mem.BufferSlice, v any) error {
	*v.(*[]byte) = data.Materialize()
	return nil
}

func (rawServerCodec) Name() string { return "proto" }

// serveRegistry serves the given server options on an in-memory listener.
// It returns a function that opens a new client connection to the server, whatever address it is given.
func serveRegistry(t *testing.T, opts ...grpc.ServerOption) func(string) (*grpc.ClientConn, error) {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer(opts...)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	return func(string) (*grpc.ClientConn, error) {
		return grpc.NewClient("passthrough:///bufnet",
			grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
			grpc.WithTransportCredentials(insecure.NewCredentials()))
	}
}

// fakeRegistryOptions are the server options that make f handle every call with raw request bytes.
func fakeRegistryOptions(f *fakeRegistry) []grpc.ServerOption {
	return []grpc.ServerOption{grpc.UnknownServiceHandler(f.handle), grpc.ForceServerCodecV2(rawServerCodec{})}
}

// startRegistry serves the given server options on an in-memory listener and returns a client connection to it.
func startRegistry(t *testing.T, opts ...grpc.ServerOption) *grpc.ClientConn {
	t.Helper()
	conn, err := serveRegistry(t, opts...)("")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// startFakeRegistry serves f and returns a client connection to it.
func startFakeRegistry(t *testing.T, f *fakeRegistry) *grpc.ClientConn {
	return startRegistry(t, fakeRegistryOptions(f)...)
}

// loadLifecycleBlob reads a lifecycle fixture captured from a real catalog as a structpb.Struct.
func loadLifecycleBlob(t *testing.T, path string) *structpb.Struct {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s := &structpb.Struct{}
	if err := protojson.Unmarshal(data, s); err != nil {
		t.Fatal(err)
	}
	return s
}

// decodeCustomSchemasRequest decodes the two string fields of the request, keyed by field number.
func decodeCustomSchemasRequest(t *testing.T, b []byte) map[protowire.Number]string {
	t.Helper()
	fields := map[protowire.Number]string{}
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 || typ != protowire.BytesType {
			t.Fatalf("bad tag in request %x", b)
		}
		b = b[n:]
		v, n := protowire.ConsumeString(b)
		if n < 0 {
			t.Fatalf("bad string in request %x", b)
		}
		fields[num] = v
		b = b[n:]
	}
	return fields
}

func TestEncodeCustomSchemasRequest(t *testing.T) {
	got := decodeCustomSchemasRequest(t, encodeCustomSchemasRequest(LifecycleSchema, "web-terminal"))
	if got[1] != LifecycleSchema || got[2] != "web-terminal" || len(got) != 2 {
		t.Errorf("decoded request = %v", got)
	}
}

func TestListCustomSchemas(t *testing.T) {
	blob := loadLifecycleBlob(t, "testdata/web-terminal-lifecycle.json")
	f := &fakeRegistry{blobs: []*structpb.Struct{blob}}
	conn := startFakeRegistry(t, f)

	got, err := listCustomSchemas(context.Background(), conn, LifecycleSchema, "web-terminal")
	if err != nil {
		t.Fatalf("listCustomSchemas: %v", err)
	}
	if len(got) != 1 || got[0].Fields["package"].GetStringValue() != "web-terminal" {
		t.Errorf("blobs = %v", got)
	}
	if f.method != customSchemasMethod {
		t.Errorf("method = %q, want %q", f.method, customSchemasMethod)
	}
	if len(f.header) != 1 || f.header[0] != "true" {
		t.Errorf("x-acknowledge-experimental = %v, want [true]", f.header)
	}
	req := decodeCustomSchemasRequest(t, f.req)
	if req[1] != LifecycleSchema || req[2] != "web-terminal" {
		t.Errorf("request = %v", req)
	}
}

func TestListCustomSchemasEmptyStream(t *testing.T) {
	conn := startFakeRegistry(t, &fakeRegistry{})
	got, err := listCustomSchemas(context.Background(), conn, LifecycleSchema, "cincinnati-operator")
	if err != nil || len(got) != 0 {
		t.Errorf("got %v, %v; want no blobs and no error", got, err)
	}
}

func TestListCustomSchemasServerError(t *testing.T) {
	conn := startFakeRegistry(t, &fakeRegistry{err: status.Error(codes.InvalidArgument, "bad package")})
	_, err := listCustomSchemas(context.Background(), conn, LifecycleSchema, "bad/name")
	if status.Code(err) != codes.InvalidArgument {
		t.Errorf("err = %v, want InvalidArgument", err)
	}
}

// An older catalog has no ExperimentalRegistry service; a real gRPC server answers Unimplemented.
func TestListCustomSchemasOlderCatalog(t *testing.T) {
	conn := startRegistry(t)
	_, err := listCustomSchemas(context.Background(), conn, LifecycleSchema, "web-terminal")
	if status.Code(err) != codes.Unimplemented {
		t.Errorf("err = %v, want Unimplemented", err)
	}
}
