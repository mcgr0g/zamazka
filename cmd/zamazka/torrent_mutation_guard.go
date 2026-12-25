package main

import (
	"context"
	"strings"
	"sync"

	"zamazka/internal/usecase/animeprocessing"
	"zamazka/internal/usecase/applyprocessing"
	"zamazka/internal/usecase/downloads"
	"zamazka/internal/usecase/processinghistory"
)

var (
	_ downloads.MutationGuard         = (*torrentMutationGuard)(nil)
	_ processinghistory.MutationGuard = (*torrentMutationGuard)(nil)
	_ applyprocessing.MutationGuard   = (*torrentMutationGuard)(nil)
	_ animeprocessing.MutationGuard   = (*torrentMutationGuard)(nil)
)

type guardEntry struct {
	ch   chan struct{}
	refs int
}

// torrentMutationGuard координирует взаимное исключение мутаций одной загрузки
// по хешу внутри процесса для сервисов истории, применения и обработки аниме.
type torrentMutationGuard struct {
	mu      sync.Mutex
	entries map[string]*guardEntry
}

// newTorrentMutationGuard создаёт внутрипроцессную блокировку мутаций по хешу.
func newTorrentMutationGuard() *torrentMutationGuard {
	return &torrentMutationGuard{
		entries: make(map[string]*guardEntry),
	}
}

// Lock захватывает исключительную блокировку мутаций для указанного хеша с учётом отмены контекста.
func (g *torrentMutationGuard) Lock(ctx context.Context, hash string) (func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	key := strings.TrimSpace(hash)
	if key == "" {
		return func() {}, nil
	}

	g.mu.Lock()
	if g.entries == nil {
		g.entries = make(map[string]*guardEntry)
	}
	entry, ok := g.entries[key]
	if !ok {
		entry = &guardEntry{ch: make(chan struct{}, 1)}
		g.entries[key] = entry
	}
	entry.refs++
	g.mu.Unlock()

	select {
	case entry.ch <- struct{}{}:
		var once sync.Once
		return func() {
			once.Do(func() {
				<-entry.ch
				g.releaseEntry(key, entry)
			})
		}, nil
	case <-ctx.Done():
		g.releaseEntry(key, entry)
		return nil, ctx.Err()
	}
}

func (g *torrentMutationGuard) releaseEntry(key string, entry *guardEntry) {
	g.mu.Lock()
	defer g.mu.Unlock()
	entry.refs--
	if entry.refs <= 0 && g.entries[key] == entry {
		delete(g.entries, key)
	}
}
