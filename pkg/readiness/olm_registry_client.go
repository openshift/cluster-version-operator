package readiness

import (
	"context"
	"errors"
	"fmt"
	"io"

	"google.golang.org/grpc"
	"google.golang.org/grpc/encoding"
	"google.golang.org/grpc/mem"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/types/known/structpb"
)

// customSchemasMethod is the operator-registry experimental gRPC method that streams FBC blobs of a schema for a package.
const customSchemasMethod = "/api.ExperimentalRegistry/ExperimentalListPackageCustomSchemas"

// rawRequestCodec sends pre-encoded []byte requests as-is and decodes responses with the standard proto codec.
// It lets CVO call the endpoint without vendoring operator-registry's generated client.
type rawRequestCodec struct{}

func (rawRequestCodec) Marshal(v any) (mem.BufferSlice, error) {
	b, ok := v.([]byte)
	if !ok {
		return nil, fmt.Errorf("rawRequestCodec: unexpected request type %T", v)
	}
	return mem.BufferSlice{mem.SliceBuffer(b)}, nil
}

func (rawRequestCodec) Unmarshal(data mem.BufferSlice, v any) error {
	return encoding.GetCodecV2("proto").Unmarshal(data, v)
}

func (rawRequestCodec) Name() string { return "proto" }

// encodeCustomSchemasRequest encodes ExperimentalListPackageCustomSchemasRequest{schema = 1, packageName = 2}.
func encodeCustomSchemasRequest(schema, pkg string) []byte {
	var b []byte
	b = protowire.AppendTag(b, 1, protowire.BytesType)
	b = protowire.AppendString(b, schema)
	b = protowire.AppendTag(b, 2, protowire.BytesType)
	b = protowire.AppendString(b, pkg)
	return b
}

// listCustomSchemas returns the package's FBC blobs of the given schema from a catalog's registry server.
// An empty result means the catalog has no such blob for the package.
func listCustomSchemas(ctx context.Context, conn grpc.ClientConnInterface, schema, pkg string) ([]*structpb.Struct, error) {
	ctx = metadata.AppendToOutgoingContext(ctx, "x-acknowledge-experimental", "true")
	stream, err := conn.NewStream(ctx, &grpc.StreamDesc{ServerStreams: true}, customSchemasMethod, grpc.ForceCodecV2(rawRequestCodec{}))
	if err != nil {
		return nil, err
	}
	// On io.EOF the server already ended the stream; RecvMsg reports its status.
	if err := stream.SendMsg(encodeCustomSchemasRequest(schema, pkg)); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if err := stream.CloseSend(); err != nil {
		return nil, err
	}
	var blobs []*structpb.Struct
	for {
		blob := &structpb.Struct{}
		err := stream.RecvMsg(blob)
		if errors.Is(err, io.EOF) {
			return blobs, nil
		}
		if err != nil {
			return nil, err
		}
		blobs = append(blobs, blob)
	}
}
