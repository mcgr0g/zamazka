package domain

import (
	"math"
	"path/filepath"
	"reflect"
	"testing"
)

func TestIsDownloadCompleteForRedownload(t *testing.T) {
	cases := []struct {
		name     string
		progress float64
		state    string
		want     bool
	}{
		{"uploading", 1.0, "uploading", true},
		{"stalledup mixed case", 1.0, " StalledUP ", true},
		{"queuedup", 1.0, "queuedUP", true},
		{"forcedup", 1.0, "forcedUP", true},
		{"pausedup", 1.0, "pausedUP", true},
		{"stoppedup", 1.0, "stoppedUP", true},
		{"below 100", 0.999, "uploading", false},
		{"nan progress", math.NaN(), "uploading", false},
		{"checkingUP", 1.0, "checkingUP", false},
		{"checkingDL", 1.0, "checkingDL", false},
		{"moving", 1.0, "moving", false},
		{"downloading", 0.5, "downloading", false},
		{"metaDL", 0.0, "metaDL", false},
		{"missingFiles", 1.0, "missingFiles", false},
		{"error", 1.0, "error", false},
		{"empty state", 1.0, "", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsDownloadCompleteForRedownload(tc.progress, tc.state); got != tc.want {
				t.Fatalf("IsDownloadCompleteForRedownload(%v, %q) = %v, want %v", tc.progress, tc.state, got, tc.want)
			}
		})
	}
}

func TestHistoryReplaceTargetValid(t *testing.T) {
	validKey := HistoryKey{ContentType: CategorySerial, ID: "id-1"}
	var nilTarget *HistoryReplaceTarget
	if nilTarget.Valid() {
		t.Fatal("nil target must be invalid")
	}
	if (&HistoryReplaceTarget{Key: HistoryKey{ContentType: "bad", ID: "id-1"}, OldHash: "h1", ExpectedRevision: "r1"}).Valid() {
		t.Fatal("invalid key must be rejected")
	}
	if (&HistoryReplaceTarget{Key: validKey, OldHash: "   ", ExpectedRevision: "r1"}).Valid() {
		t.Fatal("blank hash must be rejected")
	}
	if (&HistoryReplaceTarget{Key: validKey, OldHash: "h1", ExpectedRevision: ""}).Valid() {
		t.Fatal("empty revision must be rejected")
	}
	if !(&HistoryReplaceTarget{Key: validKey, OldHash: "h1", ExpectedRevision: "r1"}).Valid() {
		t.Fatal("valid target must pass")
	}
}

func makeCandidate(hash, title, savePath, sourcePath string, orphaned bool, files []InputSnapshotFile) RedownloadHistoryCandidate {
	return RedownloadHistoryCandidate{
		Key:         HistoryKey{ContentType: CategorySerial, ID: "id-" + hash},
		TorrentHash: hash,
		Revision:    HistoryRevision("rev-" + hash),
		Orphaned:    orphaned,
		Title:       title,
		SavePath:    savePath,
		Snapshot:    BuildInputSnapshot(hash, files, "v1", "v1"),
		Fact:        EnrichmentFact{SourcePath: sourcePath},
	}
}

func TestEvaluateRedownloadMatch_SizeChangedAndSingleFileMovie(t *testing.T) {
	movieCand := makeCandidate(
		"old-movie",
		"Dune",
		"/downloads/movie",
		"/downloads/radarr",
		false,
		[]InputSnapshotFile{{Path: "Dune.2021.mkv", Size: 1000}},
	)
	dl := RedownloadTorrentInput{
		Hash:        "new-movie",
		SavePath:    "/downloads/movie",
		ContentPath: filepath.FromSlash("/downloads/radarr/Dune.2021.mkv"),
		Progress:    1.0,
		State:       "stalledUP",
	}
	res := EvaluateRedownloadMatch(&dl, []InputSnapshotFile{{Path: "Dune.2021.mkv", Size: 2500}}, []RedownloadHistoryCandidate{movieCand})
	if res.Status != RedownloadStatusReady || res.Candidate == nil || res.Candidate.TorrentHash != "old-movie" {
		t.Fatalf("expected ready match for old-movie, got %+v", res)
	}
	if !res.PathMatch {
		t.Fatal("expected exact single-file ContentPath match")
	}
	if res.Diff.SizeChangedCount != 1 || !reflect.DeepEqual(res.Diff.ChangeKinds, []RedownloadChangeKind{RedownloadChangeSizeChanged}) {
		t.Fatalf("unexpected diff: %+v", res.Diff)
	}

	// Series multi-file size change (orphaned candidate should also match).
	seriesCand := makeCandidate(
		"old-series",
		"Show",
		"/downloads/series",
		"/downloads/sonarr",
		true,
		[]InputSnapshotFile{
			{Path: "Show/S01E01.mkv", Size: 100},
			{Path: "Show/S01E02.mkv", Size: 200},
		},
	)
	dlSeries := RedownloadTorrentInput{Hash: "new-series", SavePath: "/downloads/sonarr", Progress: 1.0, State: "stalledUP"}
	resSeries := EvaluateRedownloadMatch(&dlSeries, []InputSnapshotFile{
		{Path: "Show/S01E01.mkv", Size: 100},
		{Path: "Show/S01E02.mkv", Size: 250},
	}, []RedownloadHistoryCandidate{seriesCand})
	if resSeries.Status != RedownloadStatusReady || !resSeries.Candidate.Orphaned {
		t.Fatalf("expected ready match for orphaned candidate, got %+v", resSeries)
	}
	if resSeries.Diff.UnchangedCount != 1 || resSeries.Diff.SizeChangedCount != 1 {
		t.Fatalf("unexpected series diff: %+v", resSeries.Diff)
	}
}

func TestEvaluateRedownloadMatch_FilesAddedWithRootRename(t *testing.T) {
	cand := makeCandidate(
		"old-ani",
		"Frieren",
		"/downloads/ani-raw",
		"/downloads/ani-raw",
		false,
		[]InputSnapshotFile{
			{Path: "Frieren [1-8]/01.mkv", Size: 100},
			{Path: "Frieren [1-8]/02.mkv", Size: 200},
			{Path: "Frieren [1-8]/03.mkv", Size: 300},
		},
	)
	dl := RedownloadTorrentInput{Hash: "new-ani", SavePath: "/downloads/ani-raw", Progress: 1.0, State: "stalledUP"}
	files := []InputSnapshotFile{
		{Path: "Frieren [1-10]/01.mkv", Size: 100},
		{Path: "Frieren [1-10]/02.mkv", Size: 210},
		{Path: "Frieren [1-10]/03.mkv", Size: 300},
		{Path: "Frieren [1-10]/04.mkv", Size: 400},
	}

	res := EvaluateRedownloadMatch(&dl, files, []RedownloadHistoryCandidate{cand})
	if res.Status != RedownloadStatusReady {
		t.Fatalf("expected ready match, got %+v", res)
	}
	if res.PathMatch {
		t.Fatal("root folder changed, so PathMatch must be false")
	}
	wantKinds := []RedownloadChangeKind{RedownloadChangeFilesAdded, RedownloadChangeSizeChanged}
	if !reflect.DeepEqual(res.Diff.ChangeKinds, wantKinds) {
		t.Fatalf("ChangeKinds = %v, want %v", res.Diff.ChangeKinds, wantKinds)
	}
	if res.Diff.AddedCount != 1 || res.Diff.SizeChangedCount != 1 || res.Diff.UnchangedCount != 2 {
		t.Fatalf("unexpected diff: %+v", res.Diff)
	}
}

func TestEvaluateRedownloadMatch_FilesRenamedAndZeroSizeRejected(t *testing.T) {
	cand := makeCandidate(
		"old-ren",
		"Renamed",
		"/downloads/series",
		"/downloads/sonarr",
		false,
		[]InputSnapshotFile{
			{Path: "OldFolder/ep1.mkv", Size: 500},
			{Path: "OldFolder/ep2.mkv", Size: 600},
		},
	)
	dl := RedownloadTorrentInput{Hash: "new-ren", SavePath: "/downloads/sonarr", Progress: 1.0, State: "stalledup"}
	res := EvaluateRedownloadMatch(&dl, []InputSnapshotFile{
		{Path: "NewFolder/Show.S01E01.mkv", Size: 500},
		{Path: "NewFolder/Show.S01E02.mkv", Size: 600},
	}, []RedownloadHistoryCandidate{cand})
	if res.Status != RedownloadStatusReady {
		t.Fatalf("expected ready match, got %+v", res)
	}
	if res.Diff.RenamedCount != 2 || res.Diff.AddedCount != 0 || res.Diff.RemovedCount != 0 {
		t.Fatalf("unexpected rename diff: %+v", res.Diff)
	}
	if !reflect.DeepEqual(res.Diff.ChangeKinds, []RedownloadChangeKind{RedownloadChangeFilesRenamed}) {
		t.Fatalf("unexpected ChangeKinds: %v", res.Diff.ChangeKinds)
	}

	// Zero-byte renamed files must NOT match.
	zeroCand := makeCandidate(
		"old-zero",
		"Zero",
		"/downloads/series",
		"/downloads/sonarr",
		false,
		[]InputSnapshotFile{{Path: "Zero/a.txt", Size: 0}},
	)
	zeroRes := EvaluateRedownloadMatch(&dl, []InputSnapshotFile{{Path: "Other/b.txt", Size: 0}}, []RedownloadHistoryCandidate{zeroCand})
	if zeroRes.Status != RedownloadStatusNone {
		t.Fatalf("expected zero-byte rename not to match, got %+v", zeroRes)
	}
}

func TestEvaluateRedownloadMatch_IdenticalFiles(t *testing.T) {
	cand := makeCandidate(
		"old-id",
		"Same",
		"/downloads/series",
		"/downloads/sonarr",
		false,
		[]InputSnapshotFile{{Path: "Same/01.mkv", Size: 123}},
	)
	dl := RedownloadTorrentInput{Hash: "new-id", SavePath: "/downloads/sonarr", Progress: 1.0, State: "uploading"}
	res := EvaluateRedownloadMatch(&dl, []InputSnapshotFile{{Path: "Same/01.mkv", Size: 123}}, []RedownloadHistoryCandidate{cand})
	if res.Status != RedownloadStatusReady {
		t.Fatalf("expected ready match, got %+v", res)
	}
	if !reflect.DeepEqual(res.Diff.ChangeKinds, []RedownloadChangeKind{RedownloadChangeIdentical}) {
		t.Fatalf("unexpected ChangeKinds: %v", res.Diff.ChangeKinds)
	}
}

func TestEvaluateRedownloadMatch_GuardsAndAmbiguity(t *testing.T) {
	t.Run("shared category SavePath without file similarity returns none", func(t *testing.T) {
		cand := makeCandidate(
			"old-a",
			"Show A",
			"/downloads/sonarr",
			"/downloads/sonarr",
			false,
			[]InputSnapshotFile{{Path: "ShowA/ep1.mkv", Size: 100}},
		)
		dl := RedownloadTorrentInput{Hash: "new-b", SavePath: "/downloads/sonarr", Progress: 1.0, State: "stalledUP"}
		res := EvaluateRedownloadMatch(&dl, []InputSnapshotFile{{Path: "ShowB/ep1.mkv", Size: 999}}, []RedownloadHistoryCandidate{cand})
		if res.Status != RedownloadStatusNone {
			t.Fatalf("expected none, got %+v", res)
		}
	})

	t.Run("same root folder with completely different files is blocked", func(t *testing.T) {
		cand := makeCandidate(
			"old-root",
			"Show X",
			"/downloads/sonarr",
			"/downloads/sonarr",
			false,
			[]InputSnapshotFile{
				{Path: "ShowX/a.mkv", Size: 100},
				{Path: "ShowX/b.mkv", Size: 200},
			},
		)
		dl := RedownloadTorrentInput{Hash: "new-root", SavePath: "/downloads/sonarr", Progress: 1.0, State: "stalledUP"}
		res := EvaluateRedownloadMatch(&dl, []InputSnapshotFile{
			{Path: "ShowX/c.mkv", Size: 333},
			{Path: "ShowX/d.mkv", Size: 444},
		}, []RedownloadHistoryCandidate{cand})
		if res.Status != RedownloadStatusBlocked || res.BlockReason != BlockInsufficientSimilarity {
			t.Fatalf("expected BlockInsufficientSimilarity, got %+v", res)
		}
		if res.Candidate == nil || res.Candidate.TorrentHash != "old-root" {
			t.Fatalf("expected matched candidate attached to warning, got %+v", res.Candidate)
		}
	})

	t.Run("multiple confirmed candidates without unique path are ambiguous", func(t *testing.T) {
		c1 := makeCandidate("h1", "Beta", "/downloads/sonarr", "/downloads/sonarr", false, []InputSnapshotFile{{Path: "Dir1/ep1.mkv", Size: 100}})
		c2 := makeCandidate("h2", "Alpha", "/downloads/sonarr", "/downloads/sonarr", false, []InputSnapshotFile{{Path: "Dir2/ep1.mkv", Size: 100}})
		dl := RedownloadTorrentInput{Hash: "h3", SavePath: "/downloads/sonarr", Progress: 1.0, State: "stalledUP"}
		res := EvaluateRedownloadMatch(&dl, []InputSnapshotFile{{Path: "Dir3/ep1.mkv", Size: 100}}, []RedownloadHistoryCandidate{c1, c2})
		if res.Status != RedownloadStatusBlocked || res.BlockReason != BlockAmbiguousMatch {
			t.Fatalf("expected BlockAmbiguousMatch, got %+v", res)
		}
		if !reflect.DeepEqual(res.AmbiguousTitles, []string{"Alpha", "Beta"}) {
			t.Fatalf("unexpected AmbiguousTitles: %v", res.AmbiguousTitles)
		}
	})

	t.Run("multiple confirmed candidates tie-break on unique exact root folder", func(t *testing.T) {
		c1 := makeCandidate("h1", "Other", "/downloads/sonarr", "/downloads/sonarr", false, []InputSnapshotFile{{Path: "Dir1/ep1.mkv", Size: 100}})
		c2 := makeCandidate("h2", "Exact", "/downloads/sonarr", "/downloads/sonarr", false, []InputSnapshotFile{{Path: "Dir2/ep1.mkv", Size: 100}})
		dl := RedownloadTorrentInput{Hash: "h3", SavePath: "/downloads/sonarr", Progress: 1.0, State: "stalledUP"}
		res := EvaluateRedownloadMatch(&dl, []InputSnapshotFile{{Path: "Dir2/ep1.mkv", Size: 100}}, []RedownloadHistoryCandidate{c1, c2})
		if res.Status != RedownloadStatusReady || res.Candidate == nil || res.Candidate.TorrentHash != "h2" {
			t.Fatalf("expected tie-break to h2, got %+v", res)
		}
	})

	t.Run("skips self-hash and empty snapshot candidates", func(t *testing.T) {
		self := makeCandidate("same", "Self", "/downloads/sonarr", "/downloads/sonarr", false, []InputSnapshotFile{{Path: "A/1.mkv", Size: 10}})
		empty := RedownloadHistoryCandidate{Key: HistoryKey{ContentType: CategorySerial, ID: "e"}, TorrentHash: "other", Title: "Empty"}
		dl := RedownloadTorrentInput{Hash: "same", SavePath: "/downloads/sonarr", Progress: 1.0, State: "stalledUP"}
		res := EvaluateRedownloadMatch(&dl, []InputSnapshotFile{{Path: "A/1.mkv", Size: 10}}, []RedownloadHistoryCandidate{self, empty})
		if res.Status != RedownloadStatusNone {
			t.Fatalf("expected none, got %+v", res)
		}
	})
}
