package processor

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"zamazka/internal/domain"
	"zamazka/internal/infra/config"
	"zamazka/internal/infra/db"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
	"zamazka/internal/infra/remuxer"
	"zamazka/internal/mediaparse"
)

// mockQBitClient эмулирует поведение qBittorrent клиента для тестов
type mockQBitClient struct {
	files         []string
	category      string
	categoryCalls int
	renames       []domain.FileChange
}

func (*mockQBitClient) Login(_ context.Context) error                    { return nil }
func (*mockQBitClient) Delete(_ context.Context, _ string, _ bool) error { return nil }
func (m *mockQBitClient) SetCategory(_ context.Context, _, category string) error {
	m.category = category
	m.categoryCalls++
	return nil
}
func (m *mockQBitClient) RenameFile(_ context.Context, _, oldPath, newPath string) error {
	m.renames = append(m.renames, domain.FileChange{OldPath: oldPath, NewPath: newPath})
	return nil
}

func (*mockQBitClient) GetProperties(_ context.Context, _ string) (*qbtypes.Properties, error) {
	return nil, nil
}
func (*mockQBitClient) GetCategories(_ context.Context) (map[string]qbtypes.Category, error) {
	return nil, nil
}
func (*mockQBitClient) CreateTags(_ context.Context, _ []string) error           { return nil }
func (*mockQBitClient) AddTags(_ context.Context, _ string, _ []string) error    { return nil }
func (*mockQBitClient) RemoveTags(_ context.Context, _ string, _ []string) error { return nil }
func (*mockQBitClient) GetDownloads(_ context.Context, _ string) ([]qbtypes.Download, error) {
	return []qbtypes.Download{{Hash: "opm2", Name: "One Punch Man TV-2"}}, nil
}
func (m *mockQBitClient) GetFiles(_ context.Context, _ string) ([]qbtypes.File, error) {
	res := make([]qbtypes.File, len(m.files))
	for i, f := range m.files {
		res[i] = qbtypes.File{Name: f}
	}
	return res, nil
}

// Тест-отладчик аниме пайплайна
func TestAnimePipeline_GroupingAllTracks(t *testing.T) {
	// 1. Имитируем сложный многопапочный список файлов One Punch Man S2 из фикстуры
	mockFiles := []string{
		"One Punch Man S2 ep.01[BDRemux].mkv",
		"One Punch Man S2 ep.02[BDRemux].mkv",
		"RUS Sound/[AniPlague]/One Punch Man S2 ep.01[BDRemux].AniPlague.mka",
		"RUS Sound/[SHIZA Project]/One Punch Man S2 ep.01[BDRemux].SHIZA Project.mka",
		"RUS Sound/[SHIZA Project]/One Punch Man S2 ep.02[BDRemux].SHIZA Project.mka",
		"RUS Subs/[Cafesubs]/One Punch Man S2 ep.01[BDRemux].Cafesubs.ass",
		"RUS Subs/[Crunchyroll]/One Punch Man S2 ep.01[BDRemux].Crunchyroll.ass",
	}

	// 2. Инициализируем минимальный тестовый конфиг стратегий
	cfg := &config.Config{
		Anime: config.AnimeParserConfig{
			Strategies: []config.Strategy{
				{
					Name:          "Многопапочный релиз аниме",
					HasRootFolder: true,
					FolderPattern: "%t TV-%s",
					FilePattern:   "%* S%s ep.%e%*",
				},
			},
		},
	}
	cfg.Extensions.Extensions.Video = []string{"mkv", "mp4"}
	cfg.Extensions.Extensions.Audio = []string{"mka"}
	cfg.Extensions.Extensions.Subtitles = []string{"ass", "srt"}

	// Собираем зависимости
	mockQbit := &mockQBitClient{files: mockFiles}
	engine := mediaparse.NewEngine(cfg)

	// Метод NewService принимает logger.New("processor"), подставим заглушку для тестов
	service := NewService(mockQbit, nil, nil, engine, slog.New(slog.NewTextHandler(io.Discard, nil)))

	// 3. Формируем запрос на применение фиксов (в режиме DryRun = true)
	req := &domain.ApplyFixesRequest{
		TorrentHash: "opm2",
		Category:    domain.CategoryAnime,
		Title:       "One Punch Man",
		Season:      "02",
		DryRun:      true,
		TargetPath:  "/media/Anime/One Punch Man",
	}

	// Вызываем метод обработки второй фазы
	// (Реализацию маппинга внутри ProcessFixes мы напишем на следующем шаге)
	t.Logf("[START] Running anime processing action debugger...")
	err := service.ProcessFixes(context.Background(), req, "ani-raw", "ani-ready")
	if err != nil {
		t.Fatalf("pipeline crashed with error: %v", err)
	}
}

//nolint:gocyclo // legacy-тест переупаковки аниме, будет заменён в anime-processing
func TestAnimePipelineRemuxAvailability(t *testing.T) {
	for _, tc := range []struct {
		name     string
		utility  string
		strategy domain.AnimeStrategy
		dryRun   bool
		wantErr  bool
	}{
		{name: "missing utility", wantErr: true},
		{name: "failed utility", utility: "#!/bin/sh\nprintf 'invalid input' >&2\nexit 23\n", wantErr: true},
		{name: "dry run without utility", dryRun: true},
		{name: "flat rename without utility", strategy: domain.StrategyFlatRename},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.utility != "" && runtime.GOOS == "windows" {
				t.Skip("test utility uses a POSIX executable script")
			}
			t.Setenv("PATH", "")
			if tc.utility != "" {
				bin := t.TempDir()
				//nolint:gosec // G306: исполняемый тестовый shell-скрипт требует права 0700
				if err := os.WriteFile(filepath.Join(bin, "mkvmerge"), []byte(tc.utility), 0700); err != nil {
					t.Fatal(err)
				}
				t.Setenv("PATH", bin)
			}
			ctx := context.Background()
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			store, err := db.New(t.TempDir(), logger)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = store.Close() })
			repo := db.NewRepository(store, logger)
			if saveErr := repo.SaveAnime(ctx, &domain.Anime{
				ID: "opm2", TorrentHash: "opm2", Title: "original title",
				DetectedParts: []string{"01"}, ProcessingStatus: "idle",
				Strategy: domain.StrategyRemux.String(), Mode: domain.ModeManual.String(),
			}); saveErr != nil {
				t.Fatal(saveErr)
			}
			before, err := repo.GetAnimeByHash(ctx, "opm2")
			if err != nil {
				t.Fatal(err)
			}
			qbit := &mockQBitClient{
				files:    []string{"One Punch Man S2 ep.01[BDRemux].mkv"},
				category: "ani-raw",
			}
			cfg := &config.Config{}
			cfg.Extensions.Extensions.Video = []string{"mkv"}
			service := NewService(qbit, repo, remuxer.New(logger), mediaparse.NewEngine(cfg), logger)
			req := &domain.ApplyFixesRequest{
				TorrentHash: "opm2", Category: domain.CategoryAnime,
				Title: "One Punch Man", Season: "02",
				Mode:          domain.ModeManual,
				CustomPattern: "%t S%s ep.%e%*", AnimeStrategy: tc.strategy,
				DryRun: tc.dryRun, TargetPath: filepath.Join(t.TempDir(), "media"),
			}
			err = service.ProcessFixes(ctx, req, "ani-raw", "ani-ready")
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "mkvmerge") {
					t.Fatalf("expected preserved mkvmerge error, got %v", err)
				}
				if tc.utility == "" {
					if !errors.Is(err, exec.ErrNotFound) {
						t.Fatalf("lookup cause lost through pipeline: %v", err)
					}
				} else {
					var exitErr *exec.ExitError
					if !errors.As(err, &exitErr) || exitErr.ExitCode() != 23 {
						t.Fatalf("process failure lost through pipeline: %v", err)
					}
				}
			} else if err != nil {
				t.Fatalf("operation without remux must succeed: %v", err)
			}
			after, err := repo.GetAnimeByHash(ctx, "opm2")
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantErr || tc.dryRun {
				if qbit.category != "ani-raw" || qbit.categoryCalls != 0 || len(qbit.renames) != 0 {
					t.Fatalf("failed or dry operation changed torrent: %+v", qbit)
				}
				if !reflect.DeepEqual(before, after) {
					t.Fatalf("failed or dry operation changed history: before=%+v after=%+v", before, after)
				}
			} else {
				wantRenames := []domain.FileChange{{OldPath: qbit.files[0], NewPath: "One Punch Man - S02E01.mkv"}}
				if qbit.category != "ani-ready" || qbit.categoryCalls != 1 || !reflect.DeepEqual(qbit.renames, wantRenames) {
					t.Fatalf("flat rename did not apply expected torrent changes: %+v", qbit)
				}
				if !after.Applied || after.ProcessingStatus != "completed" || after.Strategy != domain.StrategyFlatRename.String() || !reflect.DeepEqual(after.DetectedParts, []string{"01"}) {
					t.Fatalf("flat rename did not save completed history: %+v", after)
				}
			}
			if tc.utility == "" {
				if _, err := os.Stat(req.TargetPath); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("operation must not create remux directory: %v", err)
				}
			}
		})
	}
}
