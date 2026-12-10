package grpcadapter

import (
	"context"

	"google.golang.org/grpc/metadata"

	"github.com/KucherenkoIvan/go-agent-memory/internal/features/memories/application/ports"
	"github.com/KucherenkoIvan/go-agent-memory/internal/shared/identity"
)

// Metadata keys carrying the caller to the server. Envelope, not payload —
// like authorization — so they stay outside the recall/v1 proto and the
// kernel contract is untouched. The server trusts neither value: it
// re-validates the face and re-normalizes the client.
const (
	mdFace   = "recall-face"
	mdClient = "recall-client"
)

// callerFrom reads the client-declared face and harness from metadata and
// pins the key name from the authenticated identity. An unknown face is
// dropped to "" (a hosted client too old to declare one looks the same),
// and such callers' searches go unrecorded — see ports.Caller.IsAgent.
func callerFrom(ctx context.Context, ident identity.Identity) ports.Caller {
	caller := ports.Caller{KeyName: ident.KeyName}
	md, _ := metadata.FromIncomingContext(ctx)
	if face, ok := ports.ParseFace(first(md.Get(mdFace))); ok {
		caller.Face = face
	}
	caller.Client = ports.NormalizeClient(first(md.Get(mdClient)))
	return caller
}

func first(values []string) string {
	if len(values) == 0 {
		return ""
	}
	return values[0]
}
