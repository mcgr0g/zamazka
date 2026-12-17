package domain_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

func TestNormalizeSnapshotPath(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{name: "already clean", raw: "Season 01/Episode 01.mkv", want: "Season 01/Episode 01.mkv"},
		{name: "windows separators and leading slash", raw: `\Season 01\Sub\01.ass`, want: "Season 01/Sub/01.ass"},
		{name: "multiple leading slashes and whitespace", raw: "  ///Movie/movie.mkv  ", want: "Movie/movie.mkv"},
		{name: "dot and parent cleaning", raw: "./dir/../other/./file.mkv", want: "other/file.mkv"},
		{name: "empty string", raw: "", want: ""},
		{name: "whitespace only", raw: "   \t ", want: ""},
		{name: "root slash only", raw: "///", want: ""},
		{name: "dot only", raw: "./", want: ""},
		{name: "parent escape preserved for validation", raw: "../escape.mkv", want: "../escape.mkv"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, domain.NormalizeSnapshotPath(tc.raw))
		})
	}
}

func TestBuildInputSnapshotCanonicalSorting(t *testing.T) {
	input := []domain.InputSnapshotFile{
		{Path: `\b\file.mkv`, Size: 200, Kind: "video"},
		{Path: "/a/file.mkv", Size: 100, Kind: "video"},
		{Path: "a/file.mkv", Size: 100, Kind: "audio"},
		{Path: "a/file.mkv", Size: 50, Kind: "subtitles"},
	}
	original := append([]domain.InputSnapshotFile(nil), input...)

	snap := domain.BuildInputSnapshot(" deadbeef ", input, "v1", "cfg-1")

	require.Equal(t, original, input, "input slice must not be mutated")
	require.Equal(t, domain.InputSnapshotVersion, snap.Version)
	require.Equal(t, "deadbeef", snap.TorrentHash)
	require.Equal(t, "v1", snap.ParserVersion)
	require.Equal(t, "cfg-1", snap.ConfigVersion)
	require.Len(t, snap.FilesFingerprint, 64)
	require.Equal(t, []domain.InputSnapshotFile{
		{Path: "a/file.mkv", Size: 50, Kind: "subtitles"},
		{Path: "a/file.mkv", Size: 100, Kind: "audio"},
		{Path: "a/file.mkv", Size: 100, Kind: "video"},
		{Path: "b/file.mkv", Size: 200, Kind: "video"},
	}, snap.Files)
}

func TestComputeFilesFingerprintInvarianceAndSensitivity(t *testing.T) {
	base := []domain.InputSnapshotFile{
		{Path: "Show/Season 01/E01.mkv", Size: 1024, Kind: "video"},
		{Path: "Show/Season 01/E01.ass", Size: 2048, Kind: "subtitles"},
		{Path: "Show/poster.jpg", Size: 512, Kind: "poster"},
	}
	baseFP := domain.ComputeFilesFingerprint(domain.InputSnapshotVersion, "hash-1", base)
	require.Len(t, baseFP, 64)
	require.Equal(t, strings.ToLower(baseFP), baseFP)

	reordered := []domain.InputSnapshotFile{
		{Path: `\Show\poster.jpg`, Size: 512},
		{Path: "/Show/Season 01\\E01.ass", Size: 2048, Kind: ""},
		{Path: "./Show/Season 01/../Season 01/E01.mkv", Size: 1024, Kind: "ignored"},
	}
	require.Equal(t, baseFP, domain.ComputeFilesFingerprint(domain.InputSnapshotVersion, " hash-1 ", reordered))

	t.Run("reacts to 1 byte size change", func(t *testing.T) {
		modified := append([]domain.InputSnapshotFile(nil), base...)
		modified[0].Size++
		require.NotEqual(t, baseFP, domain.ComputeFilesFingerprint(domain.InputSnapshotVersion, "hash-1", modified))
	})

	t.Run("reacts to added file", func(t *testing.T) {
		modified := append([]domain.InputSnapshotFile(nil), base...)
		modified = append(modified, domain.InputSnapshotFile{Path: "Show/extra.txt", Size: 10})
		require.NotEqual(t, baseFP, domain.ComputeFilesFingerprint(domain.InputSnapshotVersion, "hash-1", modified))
	})

	t.Run("reacts to removed file", func(t *testing.T) {
		require.NotEqual(t, baseFP, domain.ComputeFilesFingerprint(domain.InputSnapshotVersion, "hash-1", base[:2]))
	})

	t.Run("reacts to renamed file", func(t *testing.T) {
		modified := append([]domain.InputSnapshotFile(nil), base...)
		modified[2].Path = "Show/cover.jpg"
		require.NotEqual(t, baseFP, domain.ComputeFilesFingerprint(domain.InputSnapshotVersion, "hash-1", modified))
	})

	t.Run("reacts to version and torrent hash", func(t *testing.T) {
		require.NotEqual(t, baseFP, domain.ComputeFilesFingerprint(domain.InputSnapshotVersion+1, "hash-1", base))
		require.NotEqual(t, baseFP, domain.ComputeFilesFingerprint(domain.InputSnapshotVersion, "hash-2", base))
	})

	t.Run("length prefix avoids concatenation collision", func(t *testing.T) {
		fp1 := domain.ComputeFilesFingerprint(1, "ab", []domain.InputSnapshotFile{{Path: "c", Size: 10}})
		fp2 := domain.ComputeFilesFingerprint(1, "a", []domain.InputSnapshotFile{{Path: "bc", Size: 10}})
		require.NotEqual(t, fp1, fp2)
	})
}

func TestValidateInputSnapshot(t *testing.T) {
	valid := domain.BuildInputSnapshot("hash-123", []domain.InputSnapshotFile{
		{Path: "Movie/film.mkv", Size: 4096, Kind: "main"},
	}, "1", "cfg")

	require.NoError(t, domain.ValidateInputSnapshot(&valid, "hash-123"))
	require.NoError(t, domain.ValidateInputSnapshot(&valid, ""))

	tests := []struct {
		name         string
		mutate       func() *domain.InputSnapshot
		expectedHash string
	}{
		{
			name:         "nil snapshot",
			mutate:       func() *domain.InputSnapshot { return nil },
			expectedHash: "hash-123",
		},
		{
			name:         "empty snapshot",
			mutate:       func() *domain.InputSnapshot { return &domain.InputSnapshot{} },
			expectedHash: "hash-123",
		},
		{
			name: "wrong version",
			mutate: func() *domain.InputSnapshot {
				cp := valid
				cp.Version = 99
				return &cp
			},
			expectedHash: "hash-123",
		},
		{
			name: "empty hash",
			mutate: func() *domain.InputSnapshot {
				cp := valid
				cp.TorrentHash = "   "
				return &cp
			},
			expectedHash: "",
		},
		{
			name: "mismatched expected hash",
			mutate: func() *domain.InputSnapshot {
				cp := valid
				return &cp
			},
			expectedHash: "other-hash",
		},
		{
			name: "no files",
			mutate: func() *domain.InputSnapshot {
				cp := domain.BuildInputSnapshot("hash-123", nil, "1", "cfg")
				return &cp
			},
			expectedHash: "hash-123",
		},
		{
			name: "empty fingerprint",
			mutate: func() *domain.InputSnapshot {
				cp := valid
				cp.FilesFingerprint = ""
				return &cp
			},
			expectedHash: "hash-123",
		},
		{
			name: "tampered fingerprint",
			mutate: func() *domain.InputSnapshot {
				cp := valid
				cp.FilesFingerprint = strings.Repeat("0", 64)
				return &cp
			},
			expectedHash: "hash-123",
		},
		{
			name: "tampered file size",
			mutate: func() *domain.InputSnapshot {
				cp := valid
				cp.Files = append([]domain.InputSnapshotFile(nil), valid.Files...)
				cp.Files[0].Size++
				return &cp
			},
			expectedHash: "hash-123",
		},
		{
			name: "negative file size",
			mutate: func() *domain.InputSnapshot {
				cp := domain.BuildInputSnapshot("hash-123", []domain.InputSnapshotFile{
					{Path: "Movie/film.mkv", Size: -1, Kind: "main"},
				}, "1", "cfg")
				return &cp
			},
			expectedHash: "hash-123",
		},
		{
			name: "parent traversal path",
			mutate: func() *domain.InputSnapshot {
				cp := domain.BuildInputSnapshot("hash-123", []domain.InputSnapshotFile{
					{Path: "../escape.mkv", Size: 100, Kind: "main"},
				}, "1", "cfg")
				return &cp
			},
			expectedHash: "hash-123",
		},
		{
			name: "empty file path",
			mutate: func() *domain.InputSnapshot {
				cp := domain.BuildInputSnapshot("hash-123", []domain.InputSnapshotFile{
					{Path: "///", Size: 100, Kind: "main"},
				}, "1", "cfg")
				return &cp
			},
			expectedHash: "hash-123",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := domain.ValidateInputSnapshot(tc.mutate(), tc.expectedHash)
			require.Error(t, err)
			require.ErrorIs(t, err, domain.ErrApplyInvalidSnapshot)
		})
	}
}

func TestComputePlanDigest(t *testing.T) {
	require.Equal(t, "", domain.ComputePlanDigest(nil))
	require.Equal(t, "", domain.ComputePlanDigest([]byte("   \n\t ")))

	planA := []byte(`{"TorrentHash":"h1","Title":"Matrix"}`)
	planB := []byte(`{"TorrentHash":"h1","Title":"Matriy"}`)

	digestA1 := domain.ComputePlanDigest(planA)
	digestA2 := domain.ComputePlanDigest(planA)
	digestB := domain.ComputePlanDigest(planB)

	require.Len(t, digestA1, 64)
	require.Equal(t, digestA1, digestA2)
	require.NotEqual(t, digestA1, digestB)
}
