package remuxer

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"

	"zamazka/internal/domain"
)

// Права доступа для создаваемых каталогов медиатеки (rwxr-x---)
const targetDirPerms = 0750

// MKVMergeRunner управляет системными вызовами утилиты mkvmerge.
// Пассивно удовлетворяет интерфейсу processor.RemuxRunner.
type MKVMergeRunner struct {
	logger *slog.Logger
}

// New создает экземпляр раннера. Логгер передается как logger.New("remuxer").
func New(logger *slog.Logger) *MKVMergeRunner {
	return &MKVMergeRunner{
		logger: logger,
	}
}

// Execute последовательно собирает каждую серию из задачи, запуская mkvmerge через os/exec.
func (r *MKVMergeRunner) Execute(ctx context.Context, task *domain.AnimeTask) error {
	r.logger.Info("starting anime remux pipeline", "torrent_hash", task.TorrentHash, "episodes_count", len(task.Episodes))

	mkvmergePath, err := exec.LookPath("mkvmerge")
	if err != nil {
		return fmt.Errorf("failed to find required remux utility mkvmerge: %w", err)
	}

	// Создаем целевую директорию медиатеки, если её нет на NAS
	if err := os.MkdirAll(task.TargetPath, targetDirPerms); err != nil {
		return fmt.Errorf("failed to create target directory %q: %w", task.TargetPath, err)
	}

	for i := range task.Episodes {
		// Проверяем, не отменил ли пользователь операцию в UI или не остановился ли контейнер
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("remux pipeline interrupted: %w", err)
		}

		if err := r.remuxEpisode(ctx, mkvmergePath, task.SavePath, task.TargetPath, &task.Episodes[i]); err != nil {
			return fmt.Errorf("failed to process episode %d: %w", task.Episodes[i].EpisodeNum, err)
		}
	}

	return nil
}

// remuxEpisode собирает один конкретный эпизод, используя безопасную стратегию .tmp файлов
func (r *MKVMergeRunner) remuxEpisode(ctx context.Context, mkvmergePath, srcDir, dstDir string, ep *domain.AnimeEpisode) error {
	finalPath := filepath.Join(dstDir, ep.TargetName+".mkv")
	tmpPath := finalPath + ".tmp"

	r.logger.Debug("processing episode item", "episode", ep.EpisodeNum, "target", ep.TargetName)

	// Формируем аргументы для mkvmerge CLI
	// Базовый синтаксис: mkvmerge -o <выходной_файл> <видео_файл> <звук1> <субтитры1>
	args := []string{
		"-o", tmpPath,
		filepath.Join(srcDir, ep.VideoPath),
	}

	// Вшиваем внешние аудиодорожки
	for i, audio := range ep.AudioPaths {
		// Опционально: можно задать имя дорожки для Jellyfin, например --track-name 0:SHIZA
		trackName := fmt.Sprintf("Audio track %d", i+1)
		args = append(args, "--track-name", "0:"+trackName, filepath.Join(srcDir, audio))
	}

	// Вшиваем внешние субтитры
	for i, sub := range ep.SubtitlePaths {
		trackName := fmt.Sprintf("Subtitle track %d", i+1)
		args = append(args, "--track-name", "0:"+trackName, filepath.Join(srcDir, sub))
	}

	// Структурное логирование точной CLI команды перед запуском (п. 9.1 / 9.2)
	r.logger.Debug("executing mkvmerge command", "cmd", mkvmergePath, "args", args)

	// #nosec G204
	cmd := exec.CommandContext(ctx, mkvmergePath, args...)

	// Перенаправляем вывод ошибок утилиты в логгер при сбое
	if output, err := cmd.CombinedOutput(); err != nil {
		// Если процесс прерван, зачищаем за собой поврежденный временный файл
		_ = os.Remove(tmpPath)
		return fmt.Errorf("mkvmerge execution failed: %w, output: %s", err, string(output))
	}

	// Если сборка прошла успешно, атомарно переименовываем .tmp в финальный .mkv
	if err := os.Rename(tmpPath, finalPath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("failed to rename temporary remux file: %w", err)
	}

	r.logger.Info("episode remux completed successfully", "file", ep.TargetName)
	return nil
}
