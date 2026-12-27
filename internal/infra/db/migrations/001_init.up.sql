CREATE TABLE kino (
    id TEXT PRIMARY KEY,
    torrent_hash TEXT NOT NULL UNIQUE,
    title TEXT NOT NULL,
    year TEXT,
    detected_base TEXT,                  -- Общая часть имени файла/каталога фильма
    detected_parts TEXT,                 -- Плоский JSON-массив исходных переменных частиц: '["2024.1080p"]'
    custom_pattern TEXT NOT NULL DEFAULT '',
    poster_url TEXT,
    mode TEXT NOT NULL CHECK(mode IN ('auto', 'manual')),
    applied BOOLEAN NOT NULL DEFAULT 0,
    orphaned BOOLEAN NOT NULL DEFAULT 0, -- признак потеряшки
    save_path TEXT NOT NULL,
    plan_json TEXT NOT NULL DEFAULT '',
    plan_digest TEXT NOT NULL DEFAULT '',
    completed_at DATETIME NULL,
    history_revision TEXT NOT NULL DEFAULT '',
    history_summary_json TEXT NOT NULL DEFAULT '',
    history_result_json TEXT NOT NULL DEFAULT '',
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX idx_kino_applied_title ON kino(applied, title);
CREATE INDEX idx_kino_torrent_hash ON kino(torrent_hash);
CREATE INDEX idx_kino_orphaned ON kino(orphaned) WHERE orphaned = 1; -- сушим индекс потеряшек
CREATE INDEX idx_kino_orphaned_path ON kino(save_path)
    WHERE applied = 1 AND completed_at IS NOT NULL AND history_revision <> ''; -- ищем завершённые записи (включая orphaned = 1) для перезагрузки
CREATE INDEX idx_kino_history_completed ON kino(completed_at DESC, id DESC)
    WHERE applied = 1 AND completed_at IS NOT NULL AND history_revision <> '';

CREATE TABLE serial (
    id TEXT PRIMARY KEY,                -- UUID v7 (генерируется при первой записи)
    torrent_hash TEXT NOT NULL UNIQUE,
    title TEXT NOT NULL,
    detected_base TEXT,                  -- Общая неизменяемая часть имени ("Stranger Things S01E")
    detected_parts TEXT,                 -- Плоский JSON-массив исходных переменных частиц серий ('["01 Chapter One...", "02..."]')
    custom_pattern TEXT,                 -- Шаблон регулярного выражения для извлечения номеров
    poster_url TEXT,
    mode TEXT NOT NULL CHECK(mode IN ('auto', 'manual')),
    applied BOOLEAN NOT NULL DEFAULT 0,
    orphaned BOOLEAN NOT NULL DEFAULT 0, -- признак потеряшки
    save_path TEXT NOT NULL,
    plan_json TEXT NOT NULL DEFAULT '',
    plan_digest TEXT NOT NULL DEFAULT '',
    completed_at DATETIME NULL,
    history_revision TEXT NOT NULL DEFAULT '',
    history_summary_json TEXT NOT NULL DEFAULT '',
    history_result_json TEXT NOT NULL DEFAULT '',
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX idx_serial_applied_title ON serial(applied, title);
CREATE INDEX idx_serial_torrent_hash ON serial(torrent_hash);
CREATE INDEX idx_serial_orphaned ON serial(orphaned) WHERE orphaned = 1; -- ужимаем индекс потеряшек
CREATE INDEX idx_serial_orphaned_path ON serial(save_path)
    WHERE applied = 1 AND completed_at IS NOT NULL AND history_revision <> ''; -- ищем завершённые записи (включая orphaned = 1) для перезагрузки
CREATE INDEX idx_serial_history_completed ON serial(completed_at DESC, id DESC)
    WHERE applied = 1 AND completed_at IS NOT NULL AND history_revision <> '';

CREATE TABLE anime (
    id TEXT PRIMARY KEY,
    torrent_hash TEXT NOT NULL UNIQUE,
    title TEXT NOT NULL,
    season INTEGER NOT NULL DEFAULT 1, -- к удалению
    detected_base TEXT,                  -- Общая часть имени видеофайлов аниме
    detected_parts TEXT,                 -- Плоский JSON-массив исходных переменных частиц серий
    strategy TEXT NOT NULL CHECK(strategy IN ('remux', 'flat_rename')),
    mode TEXT NOT NULL CHECK(mode IN ('auto', 'manual')),
    processing_status TEXT NOT NULL DEFAULT 'idle' CHECK(processing_status IN ('idle', 'processing', 'completed', 'failed')),
    processing_error TEXT NOT NULL DEFAULT '',
    applied BOOLEAN NOT NULL DEFAULT 0,
    orphaned BOOLEAN NOT NULL DEFAULT 0,
    save_path TEXT NOT NULL,             -- Исходный каталог загрузки в qBit
    target_path TEXT,                    -- Каталог готовой аниме-медиатеки для remux
    voice_groups_json TEXT NOT NULL DEFAULT '[]',
    subtitle_groups_json TEXT NOT NULL DEFAULT '[]',
    custom_pattern TEXT NOT NULL DEFAULT '',
    poster_url TEXT NOT NULL DEFAULT '',
    plan_json TEXT NOT NULL DEFAULT '',
    plan_digest TEXT NOT NULL DEFAULT '',
    completed_at DATETIME NULL,
    history_revision TEXT NOT NULL DEFAULT '',
    history_summary_json TEXT NOT NULL DEFAULT '',
    history_result_json TEXT NOT NULL DEFAULT '',
    remux_finalization_json TEXT NULL,
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX idx_anime_hash ON anime(torrent_hash);
CREATE INDEX IF NOT EXISTS idx_anime_orphaned ON anime(orphaned) WHERE orphaned = 1;
CREATE INDEX idx_anime_orphaned_path ON anime(save_path)
    WHERE applied = 1 AND processing_status = 'completed' AND completed_at IS NOT NULL
      AND history_revision <> '' AND remux_finalization_json IS NULL; -- ищем завершённые записи (включая orphaned = 1) для перезагрузки
CREATE INDEX idx_anime_history_completed ON anime(strategy, completed_at DESC, id DESC)
    WHERE applied = 1 AND processing_status = 'completed' AND completed_at IS NOT NULL
      AND history_revision <> '' AND remux_finalization_json IS NULL;

CREATE TABLE anime_remux_episodes (
    torrent_hash TEXT NOT NULL,
    episode_number INTEGER NOT NULL,
    target_name TEXT NOT NULL,
    target_file_path TEXT NOT NULL,
    video_path TEXT NOT NULL,
    audio_paths_json TEXT NOT NULL DEFAULT '[]',
    subtitle_paths_json TEXT NOT NULL DEFAULT '[]',
    font_paths_json TEXT NOT NULL DEFAULT '[]',
    build_fingerprint TEXT NOT NULL,
    file_size INTEGER NOT NULL DEFAULT 0,
    completed_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (torrent_hash, episode_number)
);

CREATE INDEX idx_anime_remux_episodes_hash ON anime_remux_episodes(torrent_hash);

CREATE TABLE external_files (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    content_type TEXT NOT NULL CHECK(content_type IN ('serial', 'kino', 'anime')),
    torrent_hash TEXT NOT NULL,
    artifact_kind TEXT NOT NULL CHECK(artifact_kind IN ('remux_episode', 'remux_poster', 'remux_extra', 'ignore_file', 'poster_file', 'nfo_file')),
    file_path TEXT NOT NULL,
    source_path TEXT NOT NULL DEFAULT '',
    device_id INTEGER NULL,
    inode INTEGER NULL,
    file_size INTEGER NOT NULL DEFAULT 0,
    mtime_unix_nano INTEGER NOT NULL DEFAULT 0,
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    UNIQUE(content_type, torrent_hash, file_path)
);

CREATE INDEX idx_external_files_lookup ON external_files(content_type, torrent_hash);
