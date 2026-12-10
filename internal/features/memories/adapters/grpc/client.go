package grpcadapter

import (
	"context"

	recallv1 "github.com/KucherenkoIvan/go-kernel/contracts/gen/grpc/recall/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/KucherenkoIvan/go-agent-memory/internal/features/memories"
	"github.com/KucherenkoIvan/go-agent-memory/internal/features/memories/application/ports"
	"github.com/KucherenkoIvan/go-agent-memory/internal/features/memories/application/usecases/managememories"
	"github.com/KucherenkoIvan/go-agent-memory/internal/features/memories/domain"
)

// Client is the remote memories.Backend: same facade, gRPC underneath.
// Faces never know which one they got.
type Client struct {
	rpc    recallv1.MemoryServiceClient
	apiKey string
}

func NewClient(conn grpc.ClientConnInterface, apiKey string) *Client {
	return &Client{rpc: recallv1.NewMemoryServiceClient(conn), apiKey: apiKey}
}

// As returns the Service whose calls the server attributes to caller. The
// client is normalized here too: grpc-go rejects non-ASCII or control
// characters in metadata, which would fail every RPC. The key name is the
// server's to set; the client never sends one.
func (c *Client) As(caller ports.Caller) memories.Service {
	caller.Client = ports.NormalizeClient(caller.Client)
	return &remoteService{rpc: c.rpc, apiKey: c.apiKey, caller: caller}
}

type remoteService struct {
	rpc    recallv1.MemoryServiceClient
	apiKey string
	caller ports.Caller
}

func (c *remoteService) auth(ctx context.Context) context.Context {
	return metadata.AppendToOutgoingContext(ctx,
		"authorization", "Bearer "+c.apiKey,
		mdFace, c.caller.Face,
		mdClient, c.caller.Client)
}

func (c *remoteService) Store(ctx context.Context, in managememories.StoreInput) (domain.MemoryID, error) {
	resp, err := c.rpc.Store(c.auth(ctx), &recallv1.StoreRequest{
		Content: in.Content, Summary: in.Summary,
		Keywords: in.Keywords, Source: in.Source,
		TtlHours:   int32(in.TTLHours), //nolint:gosec // domain caps ttl
		Supersedes: in.Supersedes,
	})
	if err != nil {
		return "", mapRemoteError(err)
	}
	return domain.MemoryID(resp.GetId()), nil
}

func (c *remoteService) Search(ctx context.Context, filters ports.SearchFilters) (domain.SearchPage, error) {
	var since, until *timestamppb.Timestamp
	if !filters.Since.IsZero() {
		since = timestamppb.New(filters.Since)
	}
	if !filters.Until.IsZero() {
		until = timestamppb.New(filters.Until)
	}
	resp, err := c.rpc.Search(c.auth(ctx), &recallv1.SearchRequest{
		Query: filters.Query, Keywords: filters.Keywords, KeywordsAny: filters.KeywordsAny,
		Since: since, Until: until,
		Limit:       int32(filters.Limit),  //nolint:gosec // use-case caps limit
		Offset:      int32(filters.Offset), //nolint:gosec // non-negative by use-case
		Order:       filters.Order,
		SkipTotal:   filters.SkipTotal,
		IncludeDead: filters.IncludeDead,
	})
	if err != nil {
		return domain.SearchPage{}, mapRemoteError(err)
	}

	results := make([]domain.SearchResult, 0, len(resp.GetResults()))
	for _, r := range resp.GetResults() {
		results = append(results, domain.SearchResult{
			ID: r.GetId(), Summary: r.GetSummary(),
			Keywords: r.GetKeywords(), Source: r.GetSource(),
			CreatedAt: r.GetCreatedAt().AsTime(), ExpiresAt: r.GetExpiresAt().AsTime(),
			Snippet: r.GetSnippet(), Score: r.GetScore(),
			VotesUp: int(r.GetVotesUp()), VotesDown: int(r.GetVotesDown()),
			AccessCount: int(r.GetAccessCount()),
		})
	}
	return domain.SearchPage{Results: results, Total: int(resp.GetTotal())}, nil
}

func (c *remoteService) Get(ctx context.Context, id domain.MemoryID) (*domain.MemoryReadModel, error) {
	resp, err := c.rpc.Get(c.auth(ctx), &recallv1.GetRequest{Id: string(id)})
	if err != nil {
		return nil, mapRemoteError(err)
	}
	m := resp.GetMemory()
	return &domain.MemoryReadModel{
		ID: m.GetId(), Content: m.GetContent(), Summary: m.GetSummary(),
		Keywords: m.GetKeywords(), Source: m.GetSource(),
		CreatedAt: m.GetCreatedAt().AsTime(), ExpiresAt: m.GetExpiresAt().AsTime(),
		SupersededBy: m.GetSupersededBy(),
		VotesUp:      int(m.GetVotesUp()), VotesDown: int(m.GetVotesDown()),
		AccessCount: int(m.GetAccessCount()),
	}, nil
}

func (c *remoteService) Rate(ctx context.Context, id domain.MemoryID, up bool) error {
	_, err := c.rpc.Rate(c.auth(ctx), &recallv1.RateRequest{Id: string(id), Up: up})
	return mapRemoteError(err)
}

func (c *remoteService) Recall(ctx context.Context, keywords []string, text string, budgetChars int) (string, error) {
	resp, err := c.rpc.Recall(c.auth(ctx), &recallv1.RecallRequest{
		Keywords:    keywords,
		Text:        text,
		BudgetChars: int32(budgetChars), //nolint:gosec // use-case defaults budget
	})
	if err != nil {
		return "", mapRemoteError(err)
	}
	return resp.GetContext(), nil
}

func (c *remoteService) Delete(ctx context.Context, id domain.MemoryID) error {
	_, err := c.rpc.Delete(c.auth(ctx), &recallv1.DeleteRequest{Id: string(id)})
	return mapRemoteError(err)
}
