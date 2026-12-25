package downloads_test

import (
	"context"
	"errors"
	"testing"

	"zamazka/internal/domain"
	"zamazka/internal/usecase/downloads"
)

type fakeTorrentClient struct {
	torrentsByCategory map[string][]downloads.Torrent
	listErr            error
	deleteErr          error

	listCalls   []string
	deleteCalls []deleteCall
}

type deleteCall struct {
	hash        string
	deleteFiles bool
}

func (f *fakeTorrentClient) ListByCategory(_ context.Context, category string) ([]downloads.Torrent, error) {
	f.listCalls = append(f.listCalls, category)
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.torrentsByCategory[category], nil
}

func (f *fakeTorrentClient) Delete(_ context.Context, hash string, deleteFiles bool) error {
	f.deleteCalls = append(f.deleteCalls, deleteCall{hash: hash, deleteFiles: deleteFiles})
	return f.deleteErr
}

type fakeHistoryStore struct {
	animeStates map[string]domain.AnimeHistoryState
	listErr     error
	deleteErr   error

	listCalls   [][]string
	deleteCalls []historyDeleteCall
}

type historyDeleteCall struct {
	contentType domain.DownloadCategory
	hash        string
}

func (f *fakeHistoryStore) ListAnimeStatesByHashes(_ context.Context, hashes []string) (map[string]domain.AnimeHistoryState, error) {
	cp := append([]string(nil), hashes...)
	f.listCalls = append(f.listCalls, cp)
	if f.listErr != nil {
		return nil, f.listErr
	}
	out := make(map[string]domain.AnimeHistoryState)
	for _, h := range hashes {
		if st, ok := f.animeStates[h]; ok {
			out[h] = st
		}
	}
	return out, nil
}

func (f *fakeHistoryStore) DeletePendingByHash(_ context.Context, contentType domain.DownloadCategory, hash string) error {
	f.deleteCalls = append(f.deleteCalls, historyDeleteCall{contentType: contentType, hash: hash})
	return f.deleteErr
}

func defaultOptions() downloads.Options {
	return downloads.Options{
		Categories: downloads.Categories{
			SeriesPending: "sonarr",
			MoviePending:  "radarr",
			AnimePending:  "ani-raw",
		},
		RemuxTag: "zamazano",
	}
}

func TestListSeriesAndMoviesUseConfiguredCategoryWithoutHistory(t *testing.T) {
	client := &fakeTorrentClient{
		torrentsByCategory: map[string][]downloads.Torrent{
			"sonarr": {
				{Hash: "s1", Name: "Severance S02", Size: 2048, NumFiles: 10, State: "uploading", Progress: 1},
			},
			"radarr": {
				{Hash: "m1", Name: "Dune Part Two", Size: 4096, NumFiles: 1, State: "downloading", Progress: 0.5},
			},
		},
	}
	history := &fakeHistoryStore{}
	svc := downloads.NewService(client, history, defaultOptions())

	series, err := svc.List(t.Context(), domain.CategorySerial)
	if err != nil {
		t.Fatalf("List(serial): %v", err)
	}
	assertBasicDownloadItem(t, series, "s1", domain.CategorySerial)

	movies, err := svc.List(t.Context(), domain.CategoryKino)
	if err != nil {
		t.Fatalf("List(kino): %v", err)
	}
	assertBasicDownloadItem(t, movies, "m1", domain.CategoryKino)

	if len(client.listCalls) != 2 || client.listCalls[0] != "sonarr" || client.listCalls[1] != "radarr" {
		t.Fatalf("unexpected category calls: %+v", client.listCalls)
	}
	if len(history.listCalls) != 0 {
		t.Fatalf("history must not be queried for series/movies, got %+v", history.listCalls)
	}
}

func assertBasicDownloadItem(t *testing.T, items []downloads.Item, wantHash string, wantType domain.DownloadCategory) {
	t.Helper()
	if len(items) != 1 || items[0].Hash != wantHash || items[0].ContentType != wantType || !items[0].CanAnalyze || !items[0].CanDelete || items[0].CanRetry {
		t.Fatalf("unexpected %s items: %+v", wantType, items)
	}
}

func TestListEmptyReturnsEmptySliceWithoutError(t *testing.T) {
	client := &fakeTorrentClient{torrentsByCategory: map[string][]downloads.Torrent{}}
	history := &fakeHistoryStore{}
	svc := downloads.NewService(client, history, defaultOptions())

	for _, cat := range []domain.DownloadCategory{domain.CategorySerial, domain.CategoryKino, domain.CategoryAnime} {
		items, err := svc.List(t.Context(), cat)
		if err != nil {
			t.Fatalf("List(%s) error: %v", cat, err)
		}
		if items == nil || len(items) != 0 {
			t.Fatalf("List(%s) = %#v, want non-nil empty slice", cat, items)
		}
	}
	if len(history.listCalls) != 0 {
		t.Fatalf("history must not be queried when torrent list is empty")
	}
}

func TestListErrors(t *testing.T) {
	t.Run("nil client", func(t *testing.T) {
		svc := downloads.NewService(nil, &fakeHistoryStore{}, defaultOptions())
		_, err := svc.List(t.Context(), domain.CategorySerial)
		if !errors.Is(err, downloads.ErrQBittorrentUnavailable) {
			t.Fatalf("err = %v, want ErrQBittorrentUnavailable", err)
		}
	})

	t.Run("invalid content type", func(t *testing.T) {
		svc := downloads.NewService(&fakeTorrentClient{}, &fakeHistoryStore{}, defaultOptions())
		_, err := svc.List(t.Context(), domain.DownloadCategory("music"))
		if !errors.Is(err, downloads.ErrInvalidContentType) {
			t.Fatalf("err = %v, want ErrInvalidContentType", err)
		}
	})

	t.Run("unconfigured category rejects before client call", func(t *testing.T) {
		client := &fakeTorrentClient{}
		opts := defaultOptions()
		opts.Categories.AnimePending = "   "
		svc := downloads.NewService(client, &fakeHistoryStore{}, opts)

		_, err := svc.List(t.Context(), domain.CategoryAnime)
		if !errors.Is(err, downloads.ErrCategoryNotConfigured) {
			t.Fatalf("err = %v, want ErrCategoryNotConfigured", err)
		}
		if len(client.listCalls) != 0 {
			t.Fatalf("client must not be called when category is empty, got %+v", client.listCalls)
		}
	})

	t.Run("propagates auth and connection errors", func(t *testing.T) {
		for _, want := range []error{downloads.ErrQBittorrentAuth, downloads.ErrQBittorrentUnavailable} {
			client := &fakeTorrentClient{listErr: want}
			svc := downloads.NewService(client, &fakeHistoryStore{}, defaultOptions())

			_, err := svc.List(t.Context(), domain.CategorySerial)
			if !errors.Is(err, want) {
				t.Fatalf("err = %v, want %v", err, want)
			}
		}
	})
}

func TestListAnimeFilteringAndStates(t *testing.T) {
	client := &fakeTorrentClient{
		torrentsByCategory: map[string][]downloads.Torrent{
			"ani-raw": {
				{Hash: "h-tagged", Name: "Already Tagged", Tags: []string{" subs ", " ZaMaZaNo "}},
				{Hash: "h-completed", Name: "Completed In History"},
				{Hash: "h-applied", Name: "Applied In History"},
				{Hash: "h-processing", Name: "In Progress"},
				{Hash: "h-failed", Name: "Failed Remux"},
				{Hash: "h-ready", Name: "Fresh Anime"},
			},
		},
	}
	history := &fakeHistoryStore{
		animeStates: map[string]domain.AnimeHistoryState{
			"h-completed":  {TorrentHash: "h-completed", ProcessingStatus: domain.StatusCompleted, Applied: false},
			"h-applied":    {TorrentHash: "h-applied", ProcessingStatus: "idle", Applied: true},
			"h-processing": {TorrentHash: "h-processing", ProcessingStatus: domain.StatusProcessing},
			"h-failed":     {TorrentHash: "h-failed", ProcessingStatus: domain.StatusFailed, ProcessingError: "mkvmerge: disk full"},
		},
	}
	svc := downloads.NewService(client, history, defaultOptions())

	items, err := svc.List(t.Context(), domain.CategoryAnime)
	if err != nil {
		t.Fatalf("List(anime): %v", err)
	}
	if len(items) != 3 {
		t.Fatalf("expected 3 visible anime items, got %d: %+v", len(items), items)
	}

	byHash := make(map[string]downloads.Item, len(items))
	for _, it := range items {
		byHash[it.Hash] = it
	}
	assertVisibleAnimeStates(t, byHash)
}

func assertVisibleAnimeStates(t *testing.T, byHash map[string]downloads.Item) {
	t.Helper()
	expected := []struct {
		hash       string
		status     domain.AnimeProcessingStatus
		errText    string
		canAnalyze bool
		canRetry   bool
		canDelete  bool
	}{
		{hash: "h-processing", status: domain.StatusProcessing},
		{hash: "h-failed", status: domain.StatusFailed, errText: "mkvmerge: disk full", canAnalyze: true, canRetry: true, canDelete: true},
		{hash: "h-ready", status: "", canAnalyze: true, canRetry: false, canDelete: true},
	}
	for _, want := range expected {
		got, ok := byHash[want.hash]
		if !ok || got.AnimeStatus != want.status || got.ProcessingError != want.errText || got.CanAnalyze != want.canAnalyze || got.CanRetry != want.canRetry || got.CanDelete != want.canDelete {
			t.Fatalf("unexpected %s item: %+v", want.hash, got)
		}
	}
}

func TestListAnimeReturnsErrorWhenHistoryFails(t *testing.T) {
	client := &fakeTorrentClient{
		torrentsByCategory: map[string][]downloads.Torrent{
			"ani-raw": {{Hash: "h1", Name: "Frieren"}},
		},
	}
	dbErr := errors.New("sqlite busy")
	history := &fakeHistoryStore{listErr: dbErr}
	svc := downloads.NewService(client, history, defaultOptions())

	_, err := svc.List(t.Context(), domain.CategoryAnime)
	if !errors.Is(err, dbErr) {
		t.Fatalf("err = %v, want wrapped %v", err, dbErr)
	}
}

func TestGetDeleteCandidateAndDelete(t *testing.T) {
	t.Run("rejects active anime processing without touching qbittorrent or history", func(t *testing.T) {
		assertActiveAnimeDeleteRejected(t)
	})

	t.Run("successful delete removes torrent with files then cleans pending history", func(t *testing.T) {
		client := &fakeTorrentClient{
			torrentsByCategory: map[string][]downloads.Torrent{
				"ani-raw": {{Hash: "h-fail", Name: "Failed Anime"}},
			},
		}
		history := &fakeHistoryStore{
			animeStates: map[string]domain.AnimeHistoryState{
				"h-fail": {TorrentHash: "h-fail", ProcessingStatus: domain.StatusFailed, ProcessingError: "err"},
			},
		}
		svc := downloads.NewService(client, history, defaultOptions())

		if err := svc.Delete(t.Context(), domain.CategoryAnime, "h-fail"); err != nil {
			t.Fatalf("Delete: %v", err)
		}
		if len(client.deleteCalls) != 1 || client.deleteCalls[0].hash != "h-fail" || !client.deleteCalls[0].deleteFiles {
			t.Fatalf("unexpected client delete calls: %+v", client.deleteCalls)
		}
		if len(history.deleteCalls) != 1 || history.deleteCalls[0].contentType != domain.CategoryAnime || history.deleteCalls[0].hash != "h-fail" {
			t.Fatalf("unexpected history delete calls: %+v", history.deleteCalls)
		}
	})

	t.Run("qbittorrent delete failure preserves history", func(t *testing.T) {
		client := &fakeTorrentClient{
			torrentsByCategory: map[string][]downloads.Torrent{
				"sonarr": {{Hash: "s1", Name: "Show"}},
			},
			deleteErr: downloads.ErrDeleteFailed,
		}
		history := &fakeHistoryStore{}
		svc := downloads.NewService(client, history, defaultOptions())

		err := svc.Delete(t.Context(), domain.CategorySerial, "s1")
		if !errors.Is(err, downloads.ErrDeleteFailed) {
			t.Fatalf("err = %v, want ErrDeleteFailed", err)
		}
		if len(history.deleteCalls) != 0 {
			t.Fatalf("history must not be cleared when qBittorrent delete fails, got %+v", history.deleteCalls)
		}
	})

	t.Run("missing or empty hash returns ErrDownloadNotFound", func(t *testing.T) {
		client := &fakeTorrentClient{
			torrentsByCategory: map[string][]downloads.Torrent{
				"radarr": {{Hash: "m1", Name: "Movie"}},
			},
		}
		history := &fakeHistoryStore{}
		svc := downloads.NewService(client, history, defaultOptions())

		if _, err := svc.GetDeleteCandidate(t.Context(), domain.CategoryKino, "   "); !errors.Is(err, downloads.ErrDownloadNotFound) {
			t.Fatalf("empty hash err = %v, want ErrDownloadNotFound", err)
		}
		if err := svc.Delete(t.Context(), domain.CategoryKino, "other-hash"); !errors.Is(err, downloads.ErrDownloadNotFound) {
			t.Fatalf("missing hash err = %v, want ErrDownloadNotFound", err)
		}
		if len(client.deleteCalls) != 0 || len(history.deleteCalls) != 0 {
			t.Fatalf("no delete calls expected when torrent is not found")
		}
	})
}

func assertActiveAnimeDeleteRejected(t *testing.T) {
	t.Helper()
	client := &fakeTorrentClient{
		torrentsByCategory: map[string][]downloads.Torrent{
			"ani-raw": {{Hash: "h-proc", Name: "Frieren"}},
		},
	}
	history := &fakeHistoryStore{
		animeStates: map[string]domain.AnimeHistoryState{
			"h-proc": {TorrentHash: "h-proc", ProcessingStatus: domain.StatusProcessing},
		},
	}
	svc := downloads.NewService(client, history, defaultOptions())

	cand, err := svc.GetDeleteCandidate(t.Context(), domain.CategoryAnime, "h-proc")
	if !errors.Is(err, downloads.ErrAnimeProcessingActive) {
		t.Fatalf("GetDeleteCandidate err = %v, want ErrAnimeProcessingActive", err)
	}
	if cand.Name != "Frieren" {
		t.Fatalf("candidate name = %q, want Frieren", cand.Name)
	}

	err = svc.Delete(t.Context(), domain.CategoryAnime, "h-proc")
	if !errors.Is(err, downloads.ErrAnimeProcessingActive) {
		t.Fatalf("Delete err = %v, want ErrAnimeProcessingActive", err)
	}
	if len(client.deleteCalls) != 0 || len(history.deleteCalls) != 0 {
		t.Fatalf("no external delete calls allowed for active processing")
	}
}

func TestListAnimeReadsLocalStatesBeforeTagFilter(t *testing.T) {
	client := &fakeTorrentClient{
		torrentsByCategory: map[string][]downloads.Torrent{
			"ani-raw": {
				{Hash: "h-staged-tagged", Name: "Staged With Tag", Tags: []string{"ZaMaZaNo"}},
				{Hash: "h-staged-clean", Name: "Staged Without Error", Tags: []string{"zamazano"}},
				{Hash: "h-failed-tagged", Name: "Failed With Tag", Tags: []string{"zamazano"}},
				{Hash: "h-proc-tagged", Name: "Processing With Tag", Tags: []string{"zamazano"}},
				{Hash: "h-published-tagged", Name: "Published With Tag", Tags: []string{"zamazano"}},
				{Hash: "h-tagged-only", Name: "Tagged Without Local State", Tags: []string{"zamazano"}},
			},
		},
	}
	history := &fakeHistoryStore{
		animeStates: map[string]domain.AnimeHistoryState{
			"h-staged-tagged": {
				TorrentHash:             "h-staged-tagged",
				ProcessingStatus:        domain.StatusProcessing,
				ProcessingError:         "  remux finalization check failed: episode 2 missing  ",
				HasPreparedFinalization: true,
			},
			"h-staged-clean": {
				TorrentHash:             "h-staged-clean",
				HasPreparedFinalization: true,
			},
			"h-failed-tagged": {
				TorrentHash:      "h-failed-tagged",
				ProcessingStatus: domain.StatusFailed,
				ProcessingError:  "snapshot mismatch after reset",
			},
			"h-proc-tagged": {
				TorrentHash:      "h-proc-tagged",
				ProcessingStatus: domain.StatusProcessing,
			},
			"h-published-tagged": {
				TorrentHash:             "h-published-tagged",
				ProcessingStatus:        domain.StatusCompleted,
				Applied:                 true,
				HasPreparedFinalization: false,
			},
		},
	}
	svc := downloads.NewService(client, history, defaultOptions())

	items, err := svc.List(t.Context(), domain.CategoryAnime)
	if err != nil {
		t.Fatalf("List(anime): %v", err)
	}
	if len(history.listCalls) != 1 || len(history.listCalls[0]) != 6 {
		t.Fatalf("expected ListAnimeStatesByHashes to be called with all 6 candidates before tag filter, got %+v", history.listCalls)
	}
	if len(items) != 4 {
		t.Fatalf("expected 4 visible anime items, got %d: %+v", len(items), items)
	}

	byHash := make(map[string]downloads.Item, len(items))
	for _, it := range items {
		byHash[it.Hash] = it
	}
	assertTaggedAnimeItems(t, byHash)
}

func assertTaggedAnimeItems(t *testing.T, byHash map[string]downloads.Item) {
	t.Helper()
	expected := []struct {
		hash       string
		status     domain.AnimeProcessingStatus
		errText    string
		canAnalyze bool
		canRetry   bool
		canDelete  bool
	}{
		{
			hash:       "h-staged-tagged",
			status:     domain.StatusFailed,
			errText:    "remux finalization check failed: episode 2 missing",
			canAnalyze: false,
			canRetry:   true,
			canDelete:  false,
		},
		{
			hash:       "h-staged-clean",
			status:     domain.StatusProcessing,
			canAnalyze: false,
			canRetry:   true,
			canDelete:  false,
		},
		{
			hash:       "h-failed-tagged",
			status:     domain.StatusFailed,
			errText:    "snapshot mismatch after reset",
			canAnalyze: true,
			canRetry:   true,
			canDelete:  true,
		},
		{
			hash:       "h-proc-tagged",
			status:     domain.StatusProcessing,
			canAnalyze: false,
			canRetry:   false,
			canDelete:  false,
		},
	}
	for _, want := range expected {
		got, ok := byHash[want.hash]
		if !ok || got.AnimeStatus != want.status || got.ProcessingError != want.errText || got.CanAnalyze != want.canAnalyze || got.CanRetry != want.canRetry || got.CanDelete != want.canDelete {
			t.Fatalf("unexpected %s item: %+v", want.hash, got)
		}
	}
}

func TestGetDeleteCandidateAndDeleteRejectPreparedFinalization(t *testing.T) {
	client := &fakeTorrentClient{
		torrentsByCategory: map[string][]downloads.Torrent{
			"ani-raw": {{Hash: "h-staged", Name: "Staged Anime", Tags: []string{"zamazano"}}},
		},
	}
	history := &fakeHistoryStore{
		animeStates: map[string]domain.AnimeHistoryState{
			"h-staged": {
				TorrentHash:             "h-staged",
				ProcessingStatus:        domain.StatusFailed,
				ProcessingError:         "disk offline",
				HasPreparedFinalization: true,
			},
		},
	}
	svc := downloads.NewService(client, history, defaultOptions())

	cand, err := svc.GetDeleteCandidate(t.Context(), domain.CategoryAnime, "h-staged")
	if !errors.Is(err, downloads.ErrAnimeProcessingActive) {
		t.Fatalf("GetDeleteCandidate err = %v, want ErrAnimeProcessingActive", err)
	}
	if cand.CanAnalyze || cand.CanDelete || !cand.CanRetry {
		t.Fatalf("unexpected staged candidate flags: %+v", cand)
	}

	if err := svc.Delete(t.Context(), domain.CategoryAnime, "h-staged"); !errors.Is(err, downloads.ErrAnimeProcessingActive) {
		t.Fatalf("Delete err = %v, want ErrAnimeProcessingActive", err)
	}
	if len(client.deleteCalls) != 0 || len(history.deleteCalls) != 0 {
		t.Fatalf("no delete calls allowed for prepared finalization")
	}
}

type fakeMutationGuard struct {
	events   []string
	lockErr  error
	gotHash  string
	released bool
}

func (g *fakeMutationGuard) Lock(_ context.Context, hash string) (func(), error) {
	g.gotHash = hash
	g.events = append(g.events, "lock:"+hash)
	if g.lockErr != nil {
		return nil, g.lockErr
	}
	return func() {
		g.released = true
		g.events = append(g.events, "unlock:"+hash)
	}, nil
}

type recordingTorrentClient struct {
	*fakeTorrentClient
	events *[]string
}

func (r *recordingTorrentClient) ListByCategory(ctx context.Context, category string) ([]downloads.Torrent, error) {
	*r.events = append(*r.events, "list:"+category)
	return r.fakeTorrentClient.ListByCategory(ctx, category)
}

func (r *recordingTorrentClient) Delete(ctx context.Context, hash string, deleteFiles bool) error {
	*r.events = append(*r.events, "delete:"+hash)
	return r.fakeTorrentClient.Delete(ctx, hash, deleteFiles)
}

type recordingHistoryStore struct {
	*fakeHistoryStore
	events *[]string
}

func (r *recordingHistoryStore) DeletePendingByHash(ctx context.Context, contentType domain.DownloadCategory, hash string) error {
	*r.events = append(*r.events, "delete_history:"+hash)
	return r.fakeHistoryStore.DeletePendingByHash(ctx, contentType, hash)
}

func TestDeleteUsesMutationGuardAroundCandidateCheckAndCleanup(t *testing.T) {
	guard := &fakeMutationGuard{}
	baseClient := &fakeTorrentClient{
		torrentsByCategory: map[string][]downloads.Torrent{
			"radarr": {{Hash: "h-lock", Name: "Locked Movie"}},
		},
	}
	baseHistory := &fakeHistoryStore{}
	client := &recordingTorrentClient{fakeTorrentClient: baseClient, events: &guard.events}
	history := &recordingHistoryStore{fakeHistoryStore: baseHistory, events: &guard.events}

	svc := downloads.NewService(client, history, defaultOptions())
	svc.SetMutationGuard(guard)

	if err := svc.Delete(t.Context(), domain.CategoryKino, "  h-lock  "); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if !guard.released || guard.gotHash != "h-lock" {
		t.Fatalf("expected guard lock/release for h-lock, got hash=%q released=%v", guard.gotHash, guard.released)
	}
	want := []string{"lock:h-lock", "list:radarr", "delete:h-lock", "delete_history:h-lock", "unlock:h-lock"}
	if len(guard.events) != len(want) {
		t.Fatalf("events = %v, want %v", guard.events, want)
	}
	for i := range want {
		if guard.events[i] != want[i] {
			t.Fatalf("event[%d] = %q, want %q (all=%v)", i, guard.events[i], want[i], guard.events)
		}
	}

	lockErr := errors.New("canceled")
	guard2 := &fakeMutationGuard{lockErr: lockErr}
	client2 := &fakeTorrentClient{
		torrentsByCategory: map[string][]downloads.Torrent{
			"radarr": {{Hash: "h-lock", Name: "Locked Movie"}},
		},
	}
	history2 := &fakeHistoryStore{}
	svc2 := downloads.NewService(client2, history2, defaultOptions())
	svc2.SetMutationGuard(guard2)

	if err := svc2.Delete(t.Context(), domain.CategoryKino, "h-lock"); !errors.Is(err, lockErr) {
		t.Fatalf("Delete err = %v, want %v", err, lockErr)
	}
	if len(client2.deleteCalls) != 0 || len(history2.deleteCalls) != 0 {
		t.Fatalf("no delete calls allowed when lock acquisition fails")
	}
}
