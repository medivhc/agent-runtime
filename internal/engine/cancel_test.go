package engine_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/clock"
	"github.com/medivhc/agent-runtime/internal/engine"
	"github.com/medivhc/agent-runtime/internal/id"
	"github.com/medivhc/agent-runtime/internal/provider"
	"github.com/medivhc/agent-runtime/internal/session"
	"github.com/medivhc/agent-runtime/internal/store"
)

type blockingProvider struct {
	started chan struct{}
	once    sync.Once
}

func (p *blockingProvider) Name() string { return "openai" }

func (p *blockingProvider) Capabilities() provider.Capabilities {
	return provider.Capabilities{Streaming: true}
}

func (p *blockingProvider) Chat(ctx context.Context, req provider.ChatRequest) (provider.ChatResponse, error) {
	return p.ChatStream(ctx, req, nil)
}

func (p *blockingProvider) ChatStream(ctx context.Context, _ provider.ChatRequest, _ func(provider.StreamEvent) error) (provider.ChatResponse, error) {
	p.once.Do(func() { close(p.started) })
	<-ctx.Done()
	return provider.ChatResponse{}, ctx.Err()
}

func TestCancelCountsRunningAndQueuedTurns(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dir, "agent.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("store.Migrate: %v", err)
	}

	ids := id.New()
	clk := clock.System{}
	repo := session.NewSQLRepository(st, ids, clk)
	sessions := session.NewManager(repo, ids, clk)
	sess, err := sessions.Create(ctx, session.CreateOptions{
		Provider:  "openai",
		Model:     "gpt-test",
		Workspace: dir,
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	prov := &blockingProvider{started: make(chan struct{})}
	eng, err := engine.New(engine.Deps{Sessions: sessions, Provider: prov, Clock: clk})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	go func() { _ = eng.Start(ctx) }()

	for i := 0; i < 3; i++ {
		if _, err := eng.Submit(ctx, sess.ID, "wait", engine.SubmitOptions{}); err != nil {
			t.Fatalf("submit %d: %v", i, err)
		}
	}
	select {
	case <-prov.started:
	case <-time.After(5 * time.Second):
		t.Fatal("provider was not called")
	}

	n, err := eng.Cancel(context.Background(), sess.ID, "test cancel")
	if err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if n != 3 {
		t.Fatalf("cancelled turns = %d, want 3", n)
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		turns, err := sessions.ListTurns(context.Background(), sess.ID, 0, 0)
		if err != nil {
			t.Fatalf("ListTurns: %v", err)
		}
		remaining := 0
		for _, turn := range turns {
			if turn.Status == session.TurnQueued || turn.Status == session.TurnRunning {
				remaining++
			}
		}
		if remaining == 0 {
			if len(turns) != 3 {
				t.Fatalf("turns = %d, want 3", len(turns))
			}
			for _, turn := range turns {
				if turn.Status != session.TurnCancelled {
					t.Fatalf("turn %s status = %s, want cancelled", turn.ID, turn.Status)
				}
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d turns still queued/running after cancel", remaining)
		}
		time.Sleep(10 * time.Millisecond)
	}

	got, err := sessions.Get(context.Background(), sess.ID)
	if err != nil {
		t.Fatalf("Get session: %v", err)
	}
	if got.Status != session.StatusIdle {
		t.Fatalf("session status = %s, want idle", got.Status)
	}

	if err := eng.Close(context.Background()); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("Close: %v", err)
	}
}
