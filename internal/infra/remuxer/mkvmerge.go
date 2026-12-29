package remuxer

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"zamazka/internal/domain"
)

const (
	// Права для общих медиафайлов и каталогов задаются с учётом umask процесса и default ACL на NAS.
	targetDirPerms       = 0o777
	remuxOutputFilePerms = 0o666
	remuxTempTokenBytes  = 16
	maxRemuxTempAttempts = 8
	mkvmergeExecutable   = "mkvmerge"
	mkvExtension         = ".mkv"
	mkvmergeWaitDelay    = 2 * time.Second
)

// PlanEpisodeInput задаёт параметры сборки одного эпизода по подтверждённому плану обогащения.
type PlanEpisodeInput struct {
	SourceDir  string
	TargetDir  string
	TargetName string
	VideoPath  string
	Tracks     []domain.AnimeEpisodeTrackPlan
	FontPaths  []string
	TempSubDir string
}

// PlanEpisodeOutput возвращает путь и размер собранного итогового MKV-файла.
type PlanEpisodeOutput struct {
	FinalPath string
	FileSize  int64
}

// MKVMergeRunner управляет системными вызовами утилиты mkvmerge.
type MKVMergeRunner struct {
	logger *slog.Logger
}

// New создает экземпляр раннера. Логгер передается как logMgr.Logger("remuxer").
func New(logger *slog.Logger) *MKVMergeRunner {
	return &MKVMergeRunner{
		logger: logger,
	}
}

func (r *MKVMergeRunner) log() *slog.Logger {
	if r != nil && r.logger != nil {
		return r.logger
	}
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// CheckAvailable проверяет наличие утилиты mkvmerge в PATH до создания каталогов.
func (*MKVMergeRunner) CheckAvailable() error {
	if _, err := exec.LookPath(mkvmergeExecutable); err != nil {
		return fmt.Errorf("find mkvmerge executable: %w", err)
	}
	return nil
}

// RemuxPlanEpisode собирает один эпизод по плану через временный .tmp файл с метаданными дорожек,
// перекодировкой не-UTF-8 субтитров и вложением шрифтов, атомарно заменяя итоговый MKV только при успехе.
func (r *MKVMergeRunner) RemuxPlanEpisode(ctx context.Context, in *PlanEpisodeInput) (PlanEpisodeOutput, error) {
	if err := ctx.Err(); err != nil {
		return PlanEpisodeOutput{}, fmt.Errorf("remux episode interrupted: %w", err)
	}

	targetDir, targetFileName, err := validatePlanInput(in)
	if err != nil {
		return PlanEpisodeOutput{}, err
	}

	mkvmergePath, err := exec.LookPath(mkvmergeExecutable)
	if err != nil {
		return PlanEpisodeOutput{}, fmt.Errorf("find mkvmerge executable: %w", err)
	}

	tempSubDir, cleanupTempSubDir, err := prepareTempSubDir(in.TempSubDir)
	if err != nil {
		return PlanEpisodeOutput{}, err
	}
	defer cleanupTempSubDir()

	if mkErr := os.MkdirAll(targetDir, targetDirPerms); mkErr != nil {
		return PlanEpisodeOutput{}, fmt.Errorf("create target directory %q: %w", targetDir, mkErr)
	}

	finalPath := filepath.Join(targetDir, targetFileName)
	tmpFile, tmpErr := createTempRemuxFile(targetDir, targetFileName)
	if tmpErr != nil {
		return PlanEpisodeOutput{}, fmt.Errorf("create temporary remux file in %q: %w", targetDir, tmpErr)
	}
	tmpPath := tmpFile.Name()
	if closeErr := tmpFile.Close(); closeErr != nil {
		_ = os.Remove(tmpPath)
		return PlanEpisodeOutput{}, fmt.Errorf("close temporary remux file %q: %w", tmpPath, closeErr)
	}

	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	args, err := r.buildPlanArgs(in, tmpPath, tempSubDir)
	if err != nil {
		return PlanEpisodeOutput{}, err
	}

	if runErr := r.runMKVMergeCommand(ctx, mkvmergePath, args, tmpPath, targetFileName); runErr != nil {
		return PlanEpisodeOutput{}, runErr
	}

	if renameErr := os.Rename(tmpPath, finalPath); renameErr != nil {
		return PlanEpisodeOutput{}, fmt.Errorf("rename temporary remux file: %w", renameErr)
	}
	cleanupTmp = false

	info, err := os.Stat(finalPath)
	if err != nil {
		return PlanEpisodeOutput{}, fmt.Errorf("stat remux output file: %w", err)
	}

	r.log().Info("planned episode remux completed", "target", targetFileName, "size", info.Size())
	return PlanEpisodeOutput{
		FinalPath: finalPath,
		FileSize:  info.Size(),
	}, nil
}

func createTempRemuxFile(targetDir, targetFileName string) (*os.File, error) {
	var tokenBytes [remuxTempTokenBytes]byte
	for range maxRemuxTempAttempts {
		if _, err := rand.Read(tokenBytes[:]); err != nil {
			return nil, fmt.Errorf("generate temporary remux file name: %w", err)
		}
		tmpPath := filepath.Join(targetDir, targetFileName+"."+hex.EncodeToString(tokenBytes[:])+".tmp")
		//nolint:gosec // G304: временный файл создаётся с O_EXCL в целевом каталоге переупаковки с учётом umask/ACL
		file, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, remuxOutputFilePerms)
		if err == nil {
			return file, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	return nil, errors.New("could not allocate unique temporary remux file name")
}

func validatePlanInput(in *PlanEpisodeInput) (targetDir, targetFileName string, err error) {
	if in == nil {
		return "", "", errors.New("remux episode requires non-nil input")
	}
	targetDir = strings.TrimSpace(in.TargetDir)
	targetName := strings.TrimSpace(in.TargetName)
	videoPath := strings.TrimSpace(in.VideoPath)
	if targetDir == "" || targetName == "" || videoPath == "" {
		return "", "", errors.New("remux episode requires target directory, target name and video path")
	}

	targetFileName = filepath.Base(targetName)
	if !strings.EqualFold(filepath.Ext(targetFileName), mkvExtension) {
		targetFileName += mkvExtension
	}
	return targetDir, targetFileName, nil
}

func prepareTempSubDir(inTempSubDir string) (dir string, cleanup func(), err error) {
	trimmed := strings.TrimSpace(inTempSubDir)
	if trimmed != "" {
		return trimmed, func() {}, nil
	}
	ownTempDir, tempErr := os.MkdirTemp("", "zamazka-subtitles-*")
	if tempErr != nil {
		return "", nil, fmt.Errorf("create subtitle temp dir: %w", tempErr)
	}
	return ownTempDir, func() {
		_ = os.RemoveAll(ownTempDir)
	}, nil
}

func (r *MKVMergeRunner) runMKVMergeCommand(ctx context.Context, mkvmergePath string, args []string, tmpPath, targetFileName string) error {
	r.log().Debug("executing planned mkvmerge command", "cmd", mkvmergePath, "target", targetFileName)

	// #nosec G204
	cmd := exec.CommandContext(ctx, mkvmergePath, args...)
	cmd.WaitDelay = mkvmergeWaitDelay
	output, err := cmd.CombinedOutput()
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("mkvmerge execution interrupted: %w", ctxErr)
	}
	if err != nil {
		return r.handleRemuxExecError(err, output, tmpPath, targetFileName)
	}
	return nil
}

func (*MKVMergeRunner) buildPlanArgs(in *PlanEpisodeInput, tmpPath, tempSubDir string) ([]string, error) {
	args := []string{
		"-o", tmpPath,
		resolveSourcePath(in.SourceDir, in.VideoPath),
	}

	for idx, tr := range in.Tracks {
		trackPath := resolveSourcePath(in.SourceDir, tr.SourcePath)
		if tr.Kind == domain.AnimeTrackKindSubtitles {
			preparedPath, err := prepareUTF8Subtitle(trackPath, tr.Language, tr.Group, idx, tempSubDir)
			if err != nil {
				return nil, fmt.Errorf("prepare subtitle track %d (%s): %w", idx, tr.SourcePath, err)
			}
			trackPath = preparedPath
		}

		args = append(args, "--language", "0:"+domain.NormalizeRemuxTrackLanguage(tr.Language))
		if group := strings.TrimSpace(tr.Group); group != "" {
			args = append(args, "--track-name", "0:"+group)
		}
		args = append(args, trackPath)
	}

	for _, fontPath := range in.FontPaths {
		fontAbs := resolveSourcePath(in.SourceDir, fontPath)
		mime, ok := fontMIMEType(fontAbs)
		if !ok {
			continue
		}
		args = append(args, "--attachment-mime-type", mime, "--attach-file", fontAbs)
	}

	return args, nil
}

func (r *MKVMergeRunner) handleRemuxExecError(err error, output []byte, tmpPath, targetFileName string) error {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		validErr := validateWarningRemuxOutput(tmpPath)
		if validErr == nil {
			r.log().Warn("mkvmerge completed with warnings", "target", targetFileName, "output", strings.TrimSpace(string(output)))
			return nil
		}
		return fmt.Errorf("mkvmerge exited with warning and invalid output (%w): %w, output: %s", validErr, err, strings.TrimSpace(string(output)))
	}
	return fmt.Errorf("mkvmerge execution failed: %w, output: %s", err, strings.TrimSpace(string(output)))
}

func validateWarningRemuxOutput(tmpPath string) error {
	info, err := os.Stat(tmpPath)
	if err != nil {
		return fmt.Errorf("stat temporary remux output: %w", err)
	}
	if info.IsDir() || !info.Mode().IsRegular() {
		return errors.New("temporary remux output is not a regular file")
	}
	if info.Size() <= 0 {
		return errors.New("temporary remux output is empty")
	}
	status, err := checkEBMLHeader(tmpPath)
	if err != nil {
		return err
	}
	if status != domain.RemuxFileIntact {
		return fmt.Errorf("invalid ebml header: %s", status)
	}
	return nil
}

func resolveSourcePath(sourceDir, filePath string) string {
	trimmed := strings.TrimSpace(filePath)
	if filepath.IsAbs(trimmed) || strings.TrimSpace(sourceDir) == "" {
		return trimmed
	}
	return filepath.Join(sourceDir, filepath.FromSlash(strings.ReplaceAll(trimmed, "\\", "/")))
}

func fontMIMEType(path string) (string, bool) {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".ttf":
		return "application/x-truetype-font", true
	case ".otf":
		return "application/vnd.ms-opentype", true
	default:
		return "", false
	}
}

// Execute последовательно собирает каждую серию из задачи, запуская mkvmerge через os/exec.
func (r *MKVMergeRunner) Execute(ctx context.Context, task *domain.AnimeTask) error {
	r.log().Info("starting anime remux pipeline", "torrent_hash", task.TorrentHash, "episodes_count", len(task.Episodes))

	mkvmergePath, err := exec.LookPath(mkvmergeExecutable)
	if err != nil {
		return fmt.Errorf("failed to find required remux utility mkvmerge: %w", err)
	}

	// Создаем целевую директорию медиатеки, если её нет на NAS
	if mkErr := os.MkdirAll(task.TargetPath, targetDirPerms); mkErr != nil {
		return fmt.Errorf("failed to create target directory %q: %w", task.TargetPath, mkErr)
	}

	for i := range task.Episodes {
		// Проверяем, не отменил ли пользователь операцию в UI или не остановился ли контейнер
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("remux pipeline interrupted: %w", ctxErr)
		}

		if epErr := r.remuxEpisode(ctx, mkvmergePath, task.SavePath, task.TargetPath, &task.Episodes[i]); epErr != nil {
			return fmt.Errorf("failed to process episode %d: %w", task.Episodes[i].EpisodeNum, epErr)
		}
	}

	return nil
}

// remuxEpisode собирает один конкретный эпизод, используя безопасную стратегию .tmp файлов
func (r *MKVMergeRunner) remuxEpisode(ctx context.Context, mkvmergePath, srcDir, dstDir string, ep *domain.AnimeEpisode) error {
	finalPath := filepath.Join(dstDir, ep.TargetName+mkvExtension)
	tmpPath := finalPath + ".tmp"

	r.log().Debug("processing episode item", "episode", ep.EpisodeNum, "target", ep.TargetName)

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
	r.log().Debug("executing mkvmerge command", "cmd", mkvmergePath, "args", args)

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

	r.log().Info("episode remux completed successfully", "file", ep.TargetName)
	return nil
}
