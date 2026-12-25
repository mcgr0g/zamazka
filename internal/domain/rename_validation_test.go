package domain

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestValidateRelativeRenamePath(t *testing.T) {
	t.Parallel()

	t.Run("accepts clean relative paths", func(t *testing.T) {
		t.Parallel()
		for _, p := range []string{
			"Show - S01E01.mkv",
			"Season 01/Show - S01E01.mkv",
			`Season 01\Show - S01E01.mkv`,
		} {
			require.NoError(t, ValidateRelativeRenamePath(p), p)
		}
	})

	t.Run("rejects unsafe or malformed paths", func(t *testing.T) {
		t.Parallel()
		for _, p := range []string{
			"",
			"   ",
			"/etc/passwd",
			`\windows\system32\file.mkv`,
			`C:\media\ep01.mkv`,
			"../ep01.mkv",
			"dir/../ep01.mkv",
			"./ep01.mkv",
			"dir//ep01.mkv",
			"dir/",
			"ep01\n.mkv",
		} {
			err := ValidateRelativeRenamePath(p)
			require.ErrorIs(t, err, ErrApplyInvalidPlan, "path=%q", p)
		}
	})
}

func TestValidateRenamePairs(t *testing.T) {
	t.Parallel()

	snapshot := []InputSnapshotFile{
		{Path: "Show/ep01.mkv", Size: 1000},
		{Path: "Show/ep02.mkv", Size: 1000},
		{Path: "Show/Show - S01E01.mkv", Size: 500},
		{Path: "Show/extra.nfo", Size: 100},
	}

	t.Run("allows valid non-colliding renames and isolated no-op", func(t *testing.T) {
		t.Parallel()
		err := ValidateRenamePairsAgainstSnapshot([]RenamePair{
			{SourcePath: "Show/ep01.mkv", TargetPath: "Show/Show - S01E01.renamed.mkv"},
			{SourcePath: "Show/ep02.mkv", TargetPath: "Show/ep02.mkv"},
		}, snapshot)
		require.NoError(t, err)
	})

	t.Run("rejects empty snapshot in ValidateRenamePairsAgainstSnapshot", func(t *testing.T) {
		t.Parallel()
		err := ValidateRenamePairsAgainstSnapshot([]RenamePair{
			{SourcePath: "Show/ep01.mkv", TargetPath: "Show/Show - S01E01.renamed.mkv"},
		}, nil)
		require.ErrorIs(t, err, ErrApplyInvalidPlan)
		require.Contains(t, err.Error(), "snapshot files are required")
	})

	t.Run("rejects source missing from snapshot", func(t *testing.T) {
		t.Parallel()
		err := ValidateRenamePairsAgainstSnapshot([]RenamePair{
			{SourcePath: "Show/tampered.mkv", TargetPath: "Show/Show - S01E03.mkv"},
		}, snapshot)
		require.ErrorIs(t, err, ErrApplyInvalidPlan)
		require.Contains(t, err.Error(), "not in snapshot")
	})

	t.Run("rejects duplicate source or target", func(t *testing.T) {
		t.Parallel()
		err := ValidateRenamePairs([]RenamePair{
			{SourcePath: "Show/ep01.mkv", TargetPath: "Show/A.mkv"},
			{SourcePath: "Show/ep01.mkv", TargetPath: "Show/B.mkv"},
		})
		require.ErrorIs(t, err, ErrApplyInvalidPlan)
		require.Contains(t, err.Error(), "duplicate source")

		err = ValidateRenamePairs([]RenamePair{
			{SourcePath: "Show/ep01.mkv", TargetPath: "Show/Same.mkv"},
			{SourcePath: "Show/ep02.mkv", TargetPath: "Show/Same.mkv"},
		})
		require.ErrorIs(t, err, ErrApplyInvalidPlan)
		require.Contains(t, err.Error(), "duplicate target")
	})

	t.Run("rejects collision with existing non-moving snapshot file", func(t *testing.T) {
		t.Parallel()
		err := ValidateRenamePairsAgainstSnapshot([]RenamePair{
			{SourcePath: "Show/ep01.mkv", TargetPath: "Show/Show - S01E01.mkv"},
		}, snapshot)
		require.ErrorIs(t, err, ErrApplyInvalidPlan)
		require.Contains(t, err.Error(), "collides with existing file")
	})

	t.Run("rejects overlapping rename chains and swaps", func(t *testing.T) {
		t.Parallel()
		err := ValidateRenamePairs([]RenamePair{
			{SourcePath: "Show/ep01.mkv", TargetPath: "Show/ep02.mkv"},
			{SourcePath: "Show/ep02.mkv", TargetPath: "Show/ep03.mkv"},
		})
		require.ErrorIs(t, err, ErrApplyInvalidPlan)
		require.Contains(t, err.Error(), "overlapping rename target")

		err = ValidateRenamePairs([]RenamePair{
			{SourcePath: "Show/ep01.mkv", TargetPath: "Show/ep02.mkv"},
			{SourcePath: "Show/ep02.mkv", TargetPath: "Show/ep01.mkv"},
		})
		require.ErrorIs(t, err, ErrApplyInvalidPlan)
		require.Contains(t, err.Error(), "overlapping rename target")
	})

	t.Run("rejects path traversal in target", func(t *testing.T) {
		t.Parallel()
		err := ValidateRenamePairs([]RenamePair{
			{SourcePath: "Show/ep01.mkv", TargetPath: "../escape.mkv"},
		})
		require.ErrorIs(t, err, ErrApplyInvalidPlan)
	})
}
